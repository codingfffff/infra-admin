package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
	"github.com/gorilla/websocket"
)

func TestCLIShellSurvivesExpiryButHonorsRevocation(t *testing.T) {
	a := &app{sessions: make(map[string]loginSession)}
	token, ok := a.issueSession(httptest.NewRecorder(), true, "tester", "", 0)
	if !ok {
		t.Fatal("login failed")
	}
	session := a.sessions[token]
	ctx, closeShell := a.terminalContext(session, token, true)
	defer closeShell()
	if _, limited := ctx.Deadline(); limited {
		t.Fatal("CLI shell has a time limit")
	}
	expired := a.sessions[token]
	expired.expires = time.Now().Add(-time.Second)
	a.sessions[token] = expired
	if _, ok := a.findSession(token, true); ok {
		t.Fatal("expired credential accepted")
	}
	a.issueSession(httptest.NewRecorder(), true, "another-user", "", 0)
	if ctx.Err() != nil {
		t.Fatal("active shell closed on expiry")
	}
	a.revokeUserSessions("tester")
	if ctx.Err() == nil {
		t.Fatal("revoked shell still open")
	}
}

func TestCLIReloginKeepsSiblingShells(t *testing.T) {
	a := &app{sessions: make(map[string]loginSession)}
	token, _ := a.issueSession(httptest.NewRecorder(), true, "tester", "", 0)
	session := a.sessions[token]
	_, first := a.terminalContext(session, token, true)
	second, closeSecond := a.terminalContext(session, token, true)
	defer closeSecond()
	next, ok := a.issueSession(httptest.NewRecorder(), true, "tester", token, 0)
	if !ok || next == token {
		t.Fatal("credential rotation failed")
	}
	if _, ok := a.findSession(token, true); ok {
		t.Fatal("old credential still accepted")
	}
	first()
	first()
	if second.Err() != nil || a.sessions[token].openShells != 1 {
		t.Fatal("closing one shell affected its sibling")
	}
	a.revokeUserSessions("tester")
	if second.Err() == nil {
		t.Fatal("revocation missed shell from previous login")
	}
}

func TestSavedPasswordSSH(t *testing.T) {
	const adminPassword = "temporary-admin-password"
	const vmPassword = "temporary-vm-password"
	dir := t.TempDir()
	dataPath, keyPath := filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key")
	store, err := infra.OpenInventory(dataPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := saveAdmin(filepath.Join(dir, "admin.json"), "admin", []byte(adminPassword))
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := infra.OpenHostsDocuments(filepath.Join(dir, "hosts.json"), store)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{store: store, admin: admin, hostDocuments: hosts, terminals: make(chan struct{}, 2), sessions: make(map[string]loginSession)}
	a.personal, err = infra.OpenInventory(filepath.Join(dir, "personal.json"), keyPath)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewUnstartedServer(a.routes())
	a.origin = "http://" + web.Listener.Addr().String()
	web.Start()
	defer web.Close()
	t.Setenv("SSHM_MANAGED_LOCAL_CONFIG", filepath.Join(dir, "local-cli.json"))
	t.Setenv("SSHM_MANAGED_CONFIG", filepath.Join(dir, "managed.json"))
	t.Setenv("SSHM_MANAGED_TOKEN", "")
	t.Setenv("SSHM_MANAGED_TOKEN_FILE", "")
	a.localCLI, err = managed.ProvisionLocalCLI(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	local, err := managed.LoadLocalCLI(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	request := func(method, path string, body any, session *http.Cookie) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, web.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", a.origin)
		if session != nil {
			req.AddCookie(session)
		}
		resp, err := web.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}
	login, _ := request("POST", "/api/login", map[string]string{"username": "admin", "password": adminPassword}, nil)
	if login.StatusCode != http.StatusNoContent || len(login.Cookies()) != 1 {
		t.Fatalf("web login status = %d", login.StatusCode)
	}
	cookie := login.Cookies()[0]
	hostKey, address, port := testssh.StartPassword(t, "testuser", vmPassword)
	registration := map[string]any{"alias": "dev-api-01", "address": address, "port": port, "username": "testuser",
		"workspace": "개발", "tags": []string{"api"}}
	withoutPassword, _ := request("POST", "/api/vms", registration, cookie)
	if withoutPassword.StatusCode != http.StatusBadRequest {
		t.Fatalf("registration without password status = %d", withoutPassword.StatusCode)
	}
	registration["sshPassword"] = vmPassword
	created, body := request("POST", "/api/vms", registration, cookie)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("VM registration = %d: %s", created.StatusCode, body)
	}
	assertNoSecret := func(body []byte) {
		t.Helper()
		for _, field := range []string{vmPassword, "sshPassword", "encryptedPassword", "hostKey"} {
			if bytes.Contains(body, []byte(field)) {
				t.Fatal("VM API exposed a password field")
			}
		}
	}
	assertNoSecret(body)
	var vm infra.VM
	if err := json.Unmarshal(body, &vm); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(dataPath)
	if err != nil || bytes.Contains(saved, []byte(vmPassword)) || !bytes.Contains(saved, []byte("encryptedPassword")) {
		t.Fatalf("inventory did not save encrypted credentials: %v", err)
	}
	reopened, err := infra.OpenInventory(dataPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	_, password, err := reopened.SSHCredentials(vm.ID)
	if err != nil || string(password) != vmPassword {
		t.Fatalf("stored password did not survive reopening: %v", err)
	}
	clear(password)
	delete(registration, "sshPassword")
	registration["workspace"] = "운영"
	updated, updatedBody := request("PUT", "/api/vms/"+vm.ID, registration, cookie)
	if updated.StatusCode != http.StatusOK {
		t.Fatalf("metadata update = %d: %s", updated.StatusCode, updatedBody)
	}
	registration["username"] = "otheruser"
	changedTarget, _ := request("PUT", "/api/vms/"+vm.ID, registration, cookie)
	if changedTarget.StatusCode != http.StatusBadRequest {
		t.Fatalf("changing SSH destination without a password = %d", changedTarget.StatusCode)
	}
	cli, err := (managed.Client{URL: web.URL}).SignIn(context.Background(), "admin", []byte(adminPassword))
	if err != nil {
		t.Fatal(err)
	}
	vms, err := cli.VMs(context.Background())
	if err != nil || len(vms) != 1 || vms[0].Workspace != "운영" {
		t.Fatalf("managed CLI inventory: %v", err)
	}
	if localVMs, err := local.VMs(context.Background()); err != nil || len(localVMs) != 1 {
		t.Fatalf("password-free local CLI inventory: %v", err)
	}
	localRequest := httptest.NewRequest("POST", web.URL+"/api/vms", strings.NewReader("{}"))
	localRequest.Header.Set("Authorization", "Bearer "+local.Token)
	localRequest.RemoteAddr = "127.0.0.1:40000"
	denied := httptest.NewRecorder()
	a.routes().ServeHTTP(denied, localRequest)
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("local CLI credential granted permission to edit inventory: %d", denied.Code)
	}
	localRequest.RemoteAddr = "203.0.113.1:40000"
	if _, ok := a.cliSession(localRequest); ok {
		t.Fatal("local CLI credential was accepted outside loopback")
	}
	_, listBody := request("GET", "/api/vms", nil, cookie)
	assertNoSecret(listBody)

	target := "ws" + strings.TrimPrefix(web.URL, "http")
	for _, session := range []struct {
		name, path string
		headers    http.Header
	}{
		{"browser", "/api/vms/", http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}, "Origin": {a.origin}}},
		{"cli", "/api/cli/vms/", http.Header{"Authorization": {"Bearer " + cli.Token}}},
		{"local-cli", "/api/cli/vms/", http.Header{"Authorization": {"Bearer " + local.Token}}},
	} {
		t.Run(session.name, func(t *testing.T) {
			conn, _, err := websocket.DefaultDialer.Dial(target+session.path+vm.ID+"/terminal", session.headers)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
			_, ready, err := conn.ReadMessage()
			if err != nil || !bytes.Contains(ready, []byte(`"ready"`)) {
				t.Fatalf("SSH session not ready: %v", err)
			}
			if err := conn.WriteMessage(websocket.BinaryMessage, []byte("hostname\n")); err != nil {
				t.Fatal(err)
			}
			kind, output, err := conn.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage || string(output) != "test-vm\n" {
				t.Fatalf("hostname output = %q, %v", output, err)
			}
		})
	}
	saved, err = os.ReadFile(dataPath)
	if err != nil || !bytes.Contains(saved, []byte(`"hostKey"`)) {
		t.Fatalf("first password SSH connection did not remember the server key: %v", err)
	}
	reopened, err = infra.OpenInventory(dataPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.VerifyHostKey(vm, hostKey); err != nil {
		t.Fatal(err)
	}
	replacement, _ := testssh.Key(t)
	if err := reopened.VerifyHostKey(vm, replacement.PublicKey()); !errors.Is(err, infra.ErrHostKeyChanged) {
		t.Fatalf("replacement server key was not refused: %v", err)
	}
	_, password, err = reopened.SSHCredentials(vm.ID)
	if err != nil || string(password) != vmPassword {
		t.Fatalf("stored password was lost after pinning the first server key: %v", err)
	}
	clear(password)

	t.Run("personal credentials and managed tunnel", func(t *testing.T) {
		route := "/api/vms/" + vm.ID + "/personal"
		resp, _ := request("PUT", route, map[string]string{"username": "testuser", "password": vmPassword}, cookie)
		if resp.StatusCode != 204 {
			t.Fatalf("personal credential status %d", resp.StatusCode)
		}
		defer request("DELETE", route, nil, cookie)
		ws, _, err := websocket.DefaultDialer.Dial(target+"/api/cli/vms/"+vm.ID+"/terminal?forward=5432", http.Header{"Authorization": {"Bearer " + local.Token}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		var ready struct{ State string }
		if err := ws.ReadJSON(&ready); err != nil || ready.State != "ready" {
			t.Fatalf("forward: %v %+v", err, ready)
		}
		if err := ws.WriteMessage(websocket.BinaryMessage, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		_, buf, err := ws.ReadMessage()
		if err != nil || string(buf) != "hello" {
			t.Fatal("tunnel echo", err)
		}
		_, raw := request("GET", "/api/activity", nil, cookie)
		var events []connectionEvent
		if err = json.Unmarshal(raw, &events); err != nil || len(events) == 0 || events[0].Channel != "CLI 포워딩" {
			t.Fatal("missing active tunnel")
		}
		resp, _ = request("DELETE", "/api/activity/"+events[0].ID, nil, cookie)
		if resp.StatusCode != 204 {
			t.Fatal(resp.Status)
		}
		if _, _, err = ws.ReadMessage(); err == nil {
			t.Fatal("terminated tunnel still open")
		}
	})
	t.Run("batch check", func(t *testing.T) {
		registration["alias"] = "bad-password"
		registration["username"] = "testuser"
		registration["sshPassword"] = "not-the-right-password"
		created, body := request("POST", "/api/vms", registration, cookie)
		if created.StatusCode != http.StatusCreated {
			t.Fatalf("second VM registration: %s", body)
		}
		var other infra.VM
		if err := json.Unmarshal(body, &other); err != nil {
			t.Fatal(err)
		}
		if _, err := local.CheckVMs(context.Background(), true); err != nil {
			t.Fatalf("local CLI batch check: %v", err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			_, body := request("GET", "/api/vms/check", nil, cookie)
			var report checkReport
			if err := json.Unmarshal(body, &report); err != nil {
				t.Fatal(err)
			}
			if !report.Running {
				if report.VMs[vm.ID].Status != "ok" || report.VMs[other.ID].Status != "auth_failed" {
					t.Fatalf("unexpected SSH checks: %s", body)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("batch SSH checks timed out")
	})

	t.Run("two-way hosts", func(t *testing.T) {
		path := filepath.Join(dir, "local-hosts")
		const unmanaged = "127.0.0.1 localhost\n"
		if err := os.WriteFile(path, []byte(unmanaged), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SSHM_MANAGED_SYNC_STATE", filepath.Join(dir, "sync.json"))
		_, data := request("GET", "/api/hosts/document", nil, cookie)
		var doc infra.HostsDocument
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		doc.Text += "10.0.0.13 web.example\n"
		webEdit, _ := request("PUT", "/api/hosts/document", doc, cookie)
		if webEdit.StatusCode != http.StatusOK {
			t.Fatalf("web edit status = %d", webEdit.StatusCode)
		}
		if changed, err := cli.SyncHosts(context.Background(), path); err != nil || !changed {
			t.Fatalf("first PC sync: changed=%v err=%v", changed, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || !strings.HasPrefix(string(raw), unmanaged) || !bytes.Contains(raw, []byte("web.example")) {
			t.Fatalf("web edit was not written to the local file: %v", err)
		}
		local := strings.Replace(string(raw), "# END INFRA ADMIN", "10.0.0.14 local.example\n# END INFRA ADMIN", 1)
		if err := os.WriteFile(path, []byte(local), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cli.SyncHosts(context.Background(), path); err != nil {
			t.Fatal(err)
		}
		_, data = request("GET", "/api/hosts/document", nil, cookie)
		if !bytes.Contains(data, []byte("local.example")) {
			t.Fatal("local edit was not visible in the web editor")
		}
		stale, _ := request("PUT", "/api/hosts/document", doc, cookie)
		if stale.StatusCode != http.StatusConflict {
			t.Fatalf("stale web edit status = %d", stale.StatusCode)
		}
	})
}
