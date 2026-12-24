package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

// TestCluster runs separate api and gateway services on real PostgreSQL and Redis. Run it with scripts/test-cluster.sh.
// It erases both databases, so the variables must never name ones in use.
func TestCluster(t *testing.T) {
	databaseURL, redisURL := os.Getenv("SSHM_TEST_DATABASE_URL"), os.Getenv("SSHM_TEST_REDIS_URL")
	if databaseURL == "" || redisURL == "" {
		t.Skip("SSHM_TEST_DATABASE_URL and SSHM_TEST_REDIS_URL are not set")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("SSHM_WEB_KEY_FILE", filepath.Join(dir, "cluster.key"))
	open := func(role string) *app {
		t.Helper()
		c, err := openCluster(databaseURL, redisURL)
		must(err)
		t.Cleanup(c.close)
		return &app{cluster: c, role: role, terminals: make(chan struct{}, 8)}
	}
	api, gateway := open(roleAPI), open(roleGateway)
	_, err := api.cluster.db.Exec(ctx, "TRUNCATE admin, users, vms, vm_groups, hosts_overrides, connections, projects, join_requests, server_uses, shortcuts, commands, alert_channels, incidents")
	must(err)
	must(api.cluster.redis.FlushDB(ctx).Err())
	// A database created before SSH keys and the audit log is upgraded at startup.
	_, err = api.cluster.db.Exec(ctx, `ALTER TABLE vms DROP COLUMN auth, DROP COLUMN env, DROP COLUMN jump; DROP TABLE audit, projects, join_requests, server_uses, shortcuts, commands, alert_channels, incidents;
		ALTER TABLE users DROP COLUMN memberships, DROP COLUMN is_admin, DROP COLUMN disabled, DROP COLUMN must_change, DROP COLUMN last_login;
		INSERT INTO users (username, name, phone, organization, password_hash, workspaces) VALUES ('old', '이름', '', '', 'x', '{개발,운영}')`)
	must(err)
	must(api.cluster.migrate())
	must(api.cluster.migrate())
	if upgraded, err := api.cluster.users("WHERE username = 'old'"); err != nil || len(upgraded) != 1 || len(upgraded[0].Memberships) != 2 || upgraded[0].roleIn("운영") != roleMember {
		t.Fatalf("workspace grants after the upgrade: %+v %v", upgraded, err)
	}

	if err := gateway.openShared(false); err == nil {
		t.Fatal("gateway started without an encryption key")
	}
	must(api.openShared(true))
	must(gateway.openShared(false))

	// A standalone data folder moves into the cluster with its passwords re-encrypted.
	const sshPassword = "ssh-test-password"
	_, address, port := testssh.StartPassword(t, "testuser", sshPassword)
	old := filepath.Join(dir, "old")
	oldKey := filepath.Join(old, "ssh.key")
	files, err := infra.OpenInventory(filepath.Join(old, "vms.json"), oldKey)
	must(err)
	vm, err := files.Put("", infra.VM{Alias: "db", Address: address, Port: port, Username: "testuser", Env: "prd"}, []byte(sshPassword))
	must(err)
	giveGroups(t, filepath.Join(old, "vms.json"), map[string]string{"db": "개발팀"}, "개발팀", "예비")
	files, err = infra.OpenInventory(filepath.Join(old, "vms.json"), oldKey)
	must(err)
	_, err = saveAdmin(filepath.Join(old, "admin.json"), "admin", []byte("admin-password"))
	must(err)
	must(os.WriteFile(filepath.Join(old, "favorites.json"), []byte(`{"":[{"id":"`+vm.ID+`","favorite":true,"connected":"2026-01-02T03:04:05Z"}]}`), 0600))
	source := &app{store: files}
	sealed, err := files.Seal(alertChannel{ID: "1"}.context(), []byte("https://chat.example.com/secret"))
	must(err)
	source.alerts.path = filepath.Join(old, "alerts.json")
	must(source.alerts.update(func(data *alertData) error {
		data.Channels = []alertChannel{{ID: "1", Name: "옛 채널", URL: sealed}}
		return nil
	}))
	must(api.importFrom(old))
	if data, err := gateway.alerts.read(); err != nil || len(data.Channels) != 1 {
		t.Fatalf("imported alert channels: %+v %v", data, err)
	} else if address, err := gateway.openAlertURL(data.Channels[0]); err != nil || address != "https://chat.example.com/secret" {
		t.Fatalf("imported webhook: %q %v", address, err)
	}
	must(api.alerts.update(func(data *alertData) error { data.Channels = nil; return nil }))
	if uses, err := gateway.uses.list(""); err != nil || len(uses) != 1 || !uses[0].Favorite || uses[0].Connected.Year() != 2026 {
		t.Fatalf("imported favourites: %+v %v", uses, err)
	}
	if vms, err := gateway.store.List(); err != nil || vms[0].Env != "prd" {
		t.Fatalf("imported environment: %+v %v", vms, err)
	}
	if err := api.importFrom(old); err == nil {
		t.Fatal("import overwrote an inventory in use")
	}
	_, password, err := gateway.store.SSHCredentials(vm.ID)
	if err != nil || string(password) != sshPassword {
		t.Fatalf("imported password: %v", err)
	}

	// The same split as deploy/nginx.conf.template.
	apiHandler, gatewayHandler := api.routes(), gateway.routes()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.ContainsFunc([]string{"/terminal", "/check", "/status", "/files", "/files/content"}, func(end string) bool { return strings.HasSuffix(r.URL.Path, end) }) {
			gatewayHandler.ServeHTTP(w, r)
		} else {
			apiHandler.ServeHTTP(w, r)
		}
	}))
	defer web.Close()
	api.origin, gateway.origin = web.URL, web.URL
	sweeping, stop := context.WithCancel(ctx)
	defer stop()
	go every(sweeping, 100*time.Millisecond, "sweep", gateway.sweepShells)

	call := func(method, path, body string, cookie *http.Cookie, status int) (string, *http.Cookie) {
		t.Helper()
		req, err := http.NewRequest(method, web.URL+path, strings.NewReader(body))
		must(err)
		if !strings.HasPrefix(path, "/api/cli/") {
			req.Header.Set("Origin", web.URL)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		must(err)
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		must(err)
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, status, raw)
		}
		if cookies := res.Cookies(); len(cookies) == 1 {
			cookie = cookies[0]
		}
		return string(raw), cookie
	}
	shell := func(cookie *http.Cookie, token string) *websocket.Conn {
		t.Helper()
		path, header := "/api/vms/", http.Header{"Origin": {web.URL}}
		if token != "" {
			path, header = "/api/cli/vms/", http.Header{"Authorization": {"Bearer " + token}}
		} else {
			header.Set("Cookie", cookie.Name+"="+cookie.Value)
		}
		ws, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(web.URL, "http")+path+vm.ID+"/terminal", header)
		if err != nil {
			t.Fatalf("terminal: %v %v", err, res)
		}
		t.Cleanup(func() { ws.Close() })
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, ready, err := ws.ReadMessage(); err != nil || !strings.Contains(string(ready), `"ready"`) {
			t.Fatalf("shell not ready: %s %v", ready, err)
		}
		return ws
	}
	open1 := func(ws *websocket.Conn) {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		if _, _, err := ws.ReadMessage(); err == nil || !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("valid shell was closed: %v", err)
		}
	}
	closed := func(ws *websocket.Conn, reason string) {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := ws.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
			t.Fatalf("shell still open after %s: %v", reason, err)
		}
	}

	const adminLogin = `{"username":"Admin","password":"admin-password"}`
	const member = `{"username":"tester","name":"테스트","phone":"010-1234-5678","organization":"개발","password":"p"}`
	const memberLogin = `{"username":"tester","password":"p"}`
	const grants = "/api/admin/users/tester/vms"
	allow := `{"vmIds":["` + vm.ID + `"]}`
	_, admin := call("POST", "/api/login", adminLogin, nil, 204)
	if found, err := gateway.allProjects(); err != nil || !slices.ContainsFunc(found, func(p projectView) bool { return p.Name == "예비" }) {
		t.Fatalf("an empty group did not become a project: %+v %v", found, err)
	}
	if vms, _ := call("GET", "/api/vms", "", admin, 200); !strings.Contains(vms, `"workspace":"개발팀"`) || !strings.Contains(vms, `"group":"개발팀"`) {
		t.Fatalf("imported group: %s", vms)
	}
	// Groups saved in the database by an earlier version are converted too.
	_, err = api.cluster.db.Exec(ctx, `UPDATE vms SET workspace = '', group_name = '운영팀'; INSERT INTO vm_groups (scope, name, position) VALUES ('shared', '운영팀', 0), ('shared', '개발팀', 1)`)
	must(err)
	must(api.adoptGroups())
	if _, found, err := api.store.FormerGroups(); found || err != nil {
		t.Fatalf("groups are left: %v %v", found, err)
	}
	if vms, err := gateway.store.List(); err != nil || vms[0].Workspace != "운영팀" {
		t.Fatalf("converted group: %+v %v", vms, err)
	}
	call("GET", "/api/vms/"+vm.ID+"/terminal", "", nil, 401)
	call("POST", "/api/signup", member, nil, 201)
	call("POST", "/api/signup", member, nil, 409)
	_, user := call("POST", "/api/login", memberLogin, nil, 204)
	call("GET", "/api/vms/"+vm.ID+"/terminal", "", user, 403)
	call("PUT", grants, allow, admin, 204)

	open1(shell(user, ""))

	ws := shell(user, "")
	call("PUT", grants, `{"vmIds":[]}`, admin, 204)
	closed(ws, "losing the grant")
	call("GET", "/api/vms", "", user, 401)

	call("PUT", grants, allow, admin, 204)
	_, user = call("POST", "/api/login", memberLogin, nil, 204)
	ws = shell(user, "")
	call("POST", "/api/logout", "", user, 204)
	closed(ws, "logout")

	_, user = call("POST", "/api/login", memberLogin, nil, 204)
	ws = shell(user, "")
	var events []connectionEvent
	raw, _ := call("GET", "/api/activity", "", admin, 200)
	must(json.Unmarshal([]byte(raw), &events))
	if events[0].User != "tester" || events[0].Status != "접속 중" || events[0].Ended != nil || events[1].Ended == nil {
		t.Fatalf("history: %+v", events[:2])
	}
	call("DELETE", "/api/activity/"+events[0].ID, "", admin, 204)
	closed(ws, "administrator termination")
	time.Sleep(200 * time.Millisecond)
	call("DELETE", "/api/activity/"+events[0].ID, "", admin, 404)
	raw, _ = call("GET", "/api/activity", "", admin, 200)
	must(json.Unmarshal([]byte(raw), &events))
	if events[0].Status != "관리자 종료" || events[0].Ended == nil {
		t.Fatalf("terminated connection: %+v", events[0])
	}

	// A CLI shell outlives its login token but not a password change.
	raw, _ = call("POST", "/api/cli/login", memberLogin, nil, 200)
	var cli struct{ Token string }
	must(json.Unmarshal([]byte(raw), &cli))
	ws = shell(nil, cli.Token)
	must(api.cluster.redis.Del(ctx, sessionKey(cli.Token)).Err())
	time.Sleep(300 * time.Millisecond)
	other := shell(user, "")
	_, renewed := call("PUT", "/api/account/password", `{"currentPassword":"p","newPassword":"q"}`, user, 204)
	closed(ws, "password change")
	closed(other, "password change")
	call("GET", "/api/vms", "", user, 401)
	call("GET", "/api/vms", "", renewed, 200)

	// Connection checks run in the gateway and are read back from Redis.
	call("POST", "/api/vms/check", "", admin, 202)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		raw, _ = call("GET", "/api/vms/check", "", admin, 200)
		if strings.Contains(raw, `"status":"ok"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("check did not finish: %s", raw)
		}
	}

	// A replaced server key is refused until an administrator resets it.
	replacement, _ := testssh.Key(t)
	if err := gateway.store.VerifyHostKey(vm, replacement.PublicKey()); err != infra.ErrHostKeyChanged {
		t.Fatalf("replaced key: %v", err)
	}
	call("DELETE", "/api/vms/"+vm.ID+"/host-key", "", renewed, 403)
	call("DELETE", "/api/vms/"+vm.ID+"/host-key", "", admin, 204)
	must(gateway.store.VerifyHostKey(vm, replacement.PublicKey()))
	call("DELETE", "/api/vms/"+vm.ID+"/host-key", "", admin, 204)
	shell(admin, "")

	// hosts edits are detected across services by revision.
	raw, _ = call("GET", "/api/hosts/document", "", admin, 200)
	var doc infra.HostsDocument
	must(json.Unmarshal([]byte(raw), &doc))
	edited, err := json.Marshal(infra.HostsDocument{Text: "10.0.0.1 web.example\n", Revision: doc.Revision})
	must(err)
	call("PUT", "/api/hosts/document", string(edited), admin, 200)
	call("PUT", "/api/hosts/document", string(edited), admin, 409)
	if raw, _ = call("GET", "/api/hosts", "", admin, 200); strings.Contains(raw, `"db"`) || !strings.Contains(raw, "web.example") {
		t.Fatalf("hosts edit: %s", raw)
	}

	// Deleting an account closes its shells and forgets its personal SSH credentials.
	call("PUT", "/api/vms/"+vm.ID+"/personal", `{"username":"testuser","password":"`+sshPassword+`"}`, renewed, 204)
	ws = shell(renewed, "")
	call("DELETE", "/api/admin/users/tester", "", renewed, 403)
	call("DELETE", "/api/admin/users/tester", "", admin, 204)
	call("DELETE", "/api/admin/users/tester", "", admin, 404)
	closed(ws, "account deletion")
	if left, err := api.personal.List(); err != nil || len(left) != 0 {
		t.Fatalf("personal credentials left: %v %v", left, err)
	}

	// Failed logins lock one account without locking out the others.
	for range 5 {
		call("POST", "/api/login", `{"username":"someone","password":"x"}`, nil, 401)
	}
	call("POST", "/api/login", `{"username":"someone","password":"x"}`, nil, 429)
	call("POST", "/api/login", adminLogin, nil, 204)

	testCLIApproval(t, web.URL, admin)
	testProjects(t, web.URL, api, gateway)
	testOperations(t, web.URL, gateway)
	testFiles(t, web.URL, gateway)

	// A key stored by the api service is used by the gateway.
	signer, private := testssh.Key(t)
	_, keyAddress, keyPort := testssh.StartKey(t, "testuser", signer.PublicKey())
	block, err := ssh.MarshalPrivateKey(private, "")
	must(err)
	request, err := json.Marshal(map[string]any{"alias": "key-vm", "address": keyAddress, "port": keyPort, "username": "testuser",
		"auth": "key", "sshKey": string(pem.EncodeToMemory(block))})
	must(err)
	raw, _ = call("POST", "/api/vms", string(request), admin, 201)
	var keyVM infra.VM
	must(json.Unmarshal([]byte(raw), &keyVM))
	if status := gateway.checkVM(ctx, keyVM.ID); status != "ok" {
		t.Fatalf("key login through the gateway: %s", status)
	}
	raw, _ = call("GET", "/api/audit", "", admin, 200)
	for _, want := range []string{"VM 등록", "접속 권한 변경", "계정 삭제", "비밀번호 변경", "SSH 서버 키 초기화", "hosts 수정"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("audit log has no %q: %s", want, raw)
		}
	}

	// Removing the VM closes even an administrator's shell.
	ws = shell(admin, "")
	call("DELETE", "/api/vms/"+vm.ID, "", admin, 204)
	closed(ws, "VM deletion")
}
