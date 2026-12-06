package infra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostsSync(t *testing.T) {
	const original = "\uFEFF# user settings\r\n127.0.0.1 localhost\r\n"
	path := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	entries := []Host{{Alias: "z-api", Group: "prod", IP: "10.0.0.2"}, {Alias: "a-db", Group: "dev", IP: "2001:db8::1"}}
	if changed, err := SyncHosts(path, entries); err != nil || !changed {
		t.Fatalf("initial sync: changed=%v err=%v", changed, err)
	}
	got := read()
	if !strings.HasPrefix(got, original+hostsBegin+"\r\n# 그룹: dev\r\n") ||
		strings.Index(got, "a-db") > strings.Index(got, "z-api") {
		t.Fatalf("unexpected hosts file:\n%s", got)
	}
	if changed, err := SyncHosts(path, entries); err != nil || changed {
		t.Fatalf("idempotent sync: changed=%v err=%v", changed, err)
	}
	if _, err := SyncHosts(path, entries[:1]); err != nil || strings.Contains(read(), "a-db") {
		t.Fatalf("removed VM remained in the hosts file: %v", err)
	}
	if _, err := SyncHosts(path, nil); err != nil || read() != original {
		t.Fatalf("original file was not restored: %v", err)
	}
	if _, err := SyncHosts(path, []Host{{Alias: "manual", Group: "dev", IP: "10.0.0.2"}}); err != nil {
		t.Fatal(err)
	}
	before := read() + "10.0.0.3 manual\r\n"
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := SyncHosts(path, []Host{{Alias: "manual", Group: "dev", IP: "10.0.0.2"}}); changed || err == nil || read() != before {
		t.Fatalf("conflicting manual record: changed=%v err=%v", changed, err)
	}
}
