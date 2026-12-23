package infra

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSystemHostsImport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts")
	const original = "\ufeff127.0.0.1 localhost INFRA-ADMIN.COM.\r\n" +
		"255.255.255.255 broadcasthost\r\n" +
		"192.0.2.12 DEV.Example.com. db # production\r\n" +
		"192.0.2.12 db\r\n2001:db8::1 db\r\nmalformed entry\r\n" +
		"# BEGIN INFRA ADMIN\r\n192.0.2.14 managed\r\n# END INFRA ADMIN\r\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadHostCandidates(path)
	want := []HostCandidate{{"dev.example.com", "dev", "192.0.2.12"}, {"db", "db", "192.0.2.12"}, {"db", "db", "2001:db8::1"}}
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("unexpected import candidates: %v, %v", entries, err)
	}
	if !LocalDomainMapped(path) {
		t.Fatal("expected the installed local domain")
	}
	if err := os.WriteFile(path, []byte(original+"192.0.2.18 infra-admin.com\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if LocalDomainMapped(path) {
		t.Fatal("conflicting mapping should disable automatic local domain activation")
	}
}

func TestImportedVMDoesNotAddManagedHostsMapping(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenInventory(filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key"))
	if err != nil {
		t.Fatal(err)
	}
	vm := VM{Alias: "db", Address: "192.0.2.12", Port: 22, Username: "operator", SkipHosts: true}
	if _, err := store.Put("", vm, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	document, err := OpenHostsDocuments(filepath.Join(dir, "hosts.json"), store)
	if err != nil {
		t.Fatal(err)
	}
	entries, entriesErr := document.Entries()
	vms, err := store.List()
	if err != nil || entriesErr != nil || len(entries) != 0 || len(vms) != 1 {
		t.Fatalf("import must keep the VM without managing its original hosts entry: %v", err)
	}
}
