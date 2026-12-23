package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
	"github.com/gorilla/websocket"
)

func TestUserSignupAndVMGrants(t *testing.T) {
	const adminPassword = "admin-test-password"
	const userPassword = "!"
	const sshPassword = "ssh-test-password"
	dir := t.TempDir()
	admin, err := saveAdmin(filepath.Join(dir, "admin.json"), "admin", []byte(adminPassword))
	if err != nil {
		t.Fatal(err)
	}
	usersPath := filepath.Join(dir, "users.json")
	users, err := openUsers(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := infra.OpenInventory(filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key"))
	if err != nil {
		t.Fatal(err)
	}
	_, address, port := testssh.StartPassword(t, "testuser", sshPassword)
	first, err := store.Put("", infra.VM{Alias: "allowed", Address: address, Port: port, Username: "testuser", Group: "개발"}, []byte(sshPassword))
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Put("", infra.VM{Alias: "hidden", Address: address, Port: port, Username: "testuser"}, []byte(sshPassword))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{admin: admin, users: users, store: store, sessions: make(map[string]loginSession), terminals: make(chan struct{}, 2)}
	web := httptest.NewUnstartedServer(a.routes())
	a.origin = "http://" + web.Listener.Addr().String()
	web.Start()
	defer web.Close()
	handler := a.routes()
	call := func(method, path, body string, cookie *http.Cookie, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, a.origin+path, strings.NewReader(body))
		if !strings.HasPrefix(path, "/api/cli/") {
			req.Header.Set("Origin", a.origin)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Del("Origin")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, status, response.Body)
		}
		return response
	}
	adminLogin := `{"username":"admin","password":"` + adminPassword + `"}`
	account := `{"username":"tester","name":"테스트","phone":"010-1234-5678","organization":"개발","password":"` + userPassword + `"}`
	memberLogin := `{"username":"tester","password":"` + userPassword + `"}`
	operator := call("POST", "/api/login", adminLogin, nil, "", 204).Result().Cookies()[0]
	call("POST", "/api/signup", account, nil, "", 201)
	call("POST", "/api/signup", account, nil, "", 409)
	member := call("POST", "/api/login", memberLogin, nil, "", 204).Result().Cookies()[0]
	call("GET", "/api/groups", "", nil, "", 401)
	call("GET", "/api/groups", "", member, "", 403)
	call("POST", "/api/groups", `{"name":"예비"}`, member, "", 403)
	call("PUT", "/api/groups", `{"previous":"개발","name":"서비스"}`, member, "", 403)
	call("DELETE", "/api/groups", `{"name":"개발"}`, member, "", 403)
	call("POST", "/api/groups", `{"name":"예비"}`, operator, "", 201)
	call("POST", "/api/groups", `{"name":"예비"}`, operator, "", 409)
	call("PUT", "/api/groups", `{"previous":"개발","name":"서비스"}`, operator, "", 200)
	if result := call("GET", "/api/groups", "", operator, "", 200).Body.String(); !strings.Contains(result, "서비스") || !strings.Contains(result, "예비") || strings.Contains(result, "개발") {
		t.Fatalf("unexpected group list: %s", result)
	}
	if result := call("GET", "/api/vms", "", member, "", 200).Body.String(); strings.TrimSpace(result) != "[]" {
		t.Fatalf("new member received an unassigned VM: %s", result)
	}
	call("GET", "/api/activity", "", member, "", 403)
	call("PUT", "/api/vms/"+first.ID+"/personal", "{}", member, "", 403)
	call("GET", "/api/admin/users", "", member, "", 403)
	call("GET", "/api/hosts/import", "", nil, "", 401)
	call("GET", "/api/hosts/import", "", member, "", 403)
	call("GET", "/api/hosts/document", "", member, "", 403)
	call("POST", "/api/vms", "{}", member, "", 403)
	call("GET", "/api/vms/"+first.ID+"/terminal", "", member, "", 403)
	grants := "/api/admin/users/tester/vms"
	call("PUT", grants, `{"vmIds":["`+first.ID+`"]}`, member, "", 403)
	call("PUT", grants, `{"vmIds":["`+first.ID+`"]}`, operator, "", 204)
	if result := call("GET", "/api/vms", "", member, "", 200).Body.String(); !strings.Contains(result, first.ID) || !strings.Contains(result, "서비스") || strings.Contains(result, other.ID) {
		t.Fatalf("unexpected member inventory: %s", result)
	}
	call("DELETE", "/api/groups", `{"name":"미분류"}`, operator, "", 400)
	call("DELETE", "/api/groups", `{"name":"서비스"}`, operator, "", 204)
	call("DELETE", "/api/groups", `{"name":"서비스"}`, operator, "", 404)
	if result := call("GET", "/api/vms", "", member, "", 200).Body.String(); !strings.Contains(result, first.ID) || !strings.Contains(result, "미분류") || strings.Contains(result, other.ID) {
		t.Fatalf("group deletion did not preserve the member's VM grant: %s", result)
	}
	accounts := call("GET", "/api/admin/users", "", operator, "", 200).Body.String()
	if !strings.Contains(accounts, "010-1234-5678") || strings.Contains(accounts, "passwordHash") {
		t.Fatal("administrator account view omitted the phone or exposed a password hash")
	}
	cli := call("POST", "/api/cli/login", memberLogin, nil, "", 200)
	var profile struct{ Token, Role string }
	if err := json.Unmarshal(cli.Body.Bytes(), &profile); err != nil || profile.Role != "user" || profile.Token == "" {
		t.Fatal("CLI did not inherit member identity")
	}
	call("GET", "/api/cli/vms/"+other.ID+"/terminal", "", nil, profile.Token, 403)
	call("GET", "/api/admin/users", "", nil, profile.Token, 401)
	call("GET", "/api/hosts/import", "", nil, profile.Token, 401)
	call("POST", "/api/cli/vms/check", "", nil, profile.Token, 202)
	if checks := call("GET", "/api/vms/check", "", nil, profile.Token, 200).Body.String(); strings.Contains(checks, other.ID) {
		t.Fatal("connection reports included an unassigned VM")
	}
	persisted, err := openUsers(usersPath)
	if err != nil {
		t.Fatal(err)
	}
	if user, ok, _ := persisted.find("tester"); !ok || len(user.VMIDs) != 1 || user.VMIDs[0] != first.ID || user.Hash == userPassword {
		t.Fatal("user or VM permissions were not saved correctly")
	}
	target := "ws" + strings.TrimPrefix(web.URL, "http") + "/api/cli/vms/" + first.ID + "/terminal"
	conn, _, err := websocket.DefaultDialer.Dial(target, http.Header{"Authorization": {"Bearer " + profile.Token}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, ready, err := conn.ReadMessage(); err != nil || !strings.Contains(string(ready), "ready") {
		t.Fatalf("granted VM did not open: %v", err)
	}
	call("PUT", grants, `{"vmIds":[]}`, operator, "", 204)
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("revoked SSH terminal was still open")
	}
	call("GET", "/api/vms", "", member, "", 401)
	call("GET", "/api/vms", "", nil, profile.Token, 401)
	member = call("POST", "/api/login", memberLogin, nil, "", 204).Result().Cookies()[0]
	call("GET", "/api/vms/"+first.ID+"/terminal", "", member, "", 403)
	call("PUT", "/api/projects/기본/members/tester", `{"role":"member","days":0}`, operator, "", 204)
	if result := call("GET", "/api/vms", "", member, "", 200).Body.String(); !strings.Contains(result, first.ID) || !strings.Contains(result, other.ID) {
		t.Fatal("missing project membership")
	}
	call("DELETE", "/api/projects/기본/members/tester", "", operator, "", 204)
	if result := call("GET", "/api/vms", "", member, "", 200).Body.String(); strings.TrimSpace(result) != "[]" {
		t.Fatalf("VMs left after leaving the project: %s", result)
	}
}
