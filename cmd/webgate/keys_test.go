package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
	"golang.org/x/crypto/ssh"
)

func TestKeyLoginAndAudit(t *testing.T) {
	dir := t.TempDir()
	store, err := infra.OpenInventory(filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key"))
	if err != nil {
		t.Fatal(err)
	}
	signer, private := testssh.Key(t)
	_, address, port := testssh.StartKey(t, "testuser", signer.PublicKey())
	block, err := ssh.MarshalPrivateKeyWithPassphrase(private, "", []byte("phrase"))
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(block))
	other, _ := testssh.Key(t)
	public := string(ssh.MarshalAuthorizedKey(other.PublicKey()))

	a := &app{store: store, origin: "http://127.0.0.1:8788", sessions: make(map[string]loginSession)}
	if err := a.audit.load(filepath.Join(dir, "audit.json")); err != nil {
		t.Fatal(err)
	}
	token, _ := a.issueSession(httptest.NewRecorder(), false, "", "", 0)
	handler := a.routes()
	call := func(method, path string, body map[string]any, status int) string {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, a.origin+path, strings.NewReader(string(raw)))
		req.Header.Set("Origin", a.origin)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		return res.Body.String()
	}
	vm := map[string]any{"alias": "key-vm", "address": address, "port": port, "username": "testuser", "auth": "key"}
	with := func(changes map[string]any) map[string]any {
		merged := make(map[string]any)
		for _, values := range []map[string]any{vm, changes} {
			for name, value := range values {
				merged[name] = value
			}
		}
		return merged
	}
	call("POST", "/api/vms", vm, 400)
	call("POST", "/api/vms", with(map[string]any{"sshKey": key}), 400)
	call("POST", "/api/vms", with(map[string]any{"sshKey": key, "sshPassphrase": "wrong"}), 400)
	call("POST", "/api/vms", with(map[string]any{"sshKey": public}), 400)
	call("POST", "/api/vms", with(map[string]any{"auth": "other", "sshPassword": "x"}), 400)
	var created infra.VM
	if err := json.Unmarshal([]byte(call("POST", "/api/vms", with(map[string]any{"sshKey": key, "sshPassphrase": "phrase"}), 201)), &created); err != nil {
		t.Fatal(err)
	}
	if status := a.checkVM(context.Background(), created.ID); status != "ok" {
		t.Fatalf("key login: %s", status)
	}
	call("PUT", "/api/vms/"+created.ID, with(map[string]any{"owner": "운영"}), 200)
	if status := a.checkVM(context.Background(), created.ID); status != "ok" {
		t.Fatalf("key was lost by a metadata edit: %s", status)
	}
	call("PUT", "/api/vms/"+created.ID, with(map[string]any{"auth": ""}), 400)

	saved, err := os.ReadFile(filepath.Join(dir, "vms.json"))
	if err != nil || strings.Contains(string(saved), "PRIVATE KEY") {
		t.Fatalf("private key stored unencrypted: %v", err)
	}
	call("DELETE", "/api/vms/"+created.ID, nil, 204)

	var reopened auditLog
	if err := reopened.load(filepath.Join(dir, "audit.json")); err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, entry := range reopened.entries {
		actions = append(actions, entry.Actor+" "+entry.Action+" "+entry.Target)
	}
	if got := strings.Join(actions, ", "); got != "관리자 VM 등록 key-vm, 관리자 VM 수정 key-vm, 관리자 VM 삭제 key-vm" {
		t.Fatalf("audit log: %s", got)
	}
	if list := call("GET", "/api/audit", nil, 200); strings.Index(list, "VM 삭제") > strings.Index(list, "VM 등록") {
		t.Fatal("audit log is not newest first")
	}
	if a.users, err = openUsers(filepath.Join(dir, "users.json")); err == nil {
		err = a.users.register(registeredUser{userProfile: userProfile{Username: "member"}})
	}
	if err != nil {
		t.Fatal(err)
	}
	token, _ = a.issueSession(httptest.NewRecorder(), false, "member", "", 0)
	call("GET", "/api/audit", nil, 403)
}
