package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
	"github.com/gorilla/websocket"
)

func TestProjects(t *testing.T) {
	dir := t.TempDir()
	admin, err := saveAdmin(filepath.Join(dir, "admin.json"), "admin", []byte("admin-password"))
	if err != nil {
		t.Fatal(err)
	}
	users, err := openUsers(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := infra.OpenInventory(filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{admin: admin, users: users, store: store, sessions: make(map[string]loginSession), terminals: make(chan struct{}, 8)}
	if err := a.projects.load(filepath.Join(dir, "projects.json")); err != nil {
		t.Fatal(err)
	}
	if err := a.uses.load(filepath.Join(dir, "favorites.json")); err != nil {
		t.Fatal(err)
	}
	if err := a.alerts.load(filepath.Join(dir, "alerts.json")); err != nil {
		t.Fatal(err)
	}
	if a.personal, err = infra.OpenInventory(filepath.Join(dir, "personal.json"), filepath.Join(dir, "ssh.key")); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewUnstartedServer(a.routes())
	a.origin = "http://" + web.Listener.Addr().String()
	web.Start()
	defer web.Close()
	testProjects(t, web.URL, a, a)
	testOperations(t, web.URL, a)
	testFiles(t, web.URL, a)
	var alerts alertStore
	if err := alerts.load(filepath.Join(dir, "alerts.json")); err != nil || len(alerts.data.Incidents) != 2 {
		t.Fatalf("incidents were not saved: %+v %v", alerts.data, err)
	}

	var reopened projectStore
	if err := reopened.load(filepath.Join(dir, "projects.json")); err != nil {
		t.Fatal(err)
	}
	if data, _ := reopened.read(); len(data.Projects) == 0 || len(data.Requests) == 0 {
		t.Fatalf("projects were not saved: %+v", data)
	}
	var uses useStore
	if err := uses.load(filepath.Join(dir, "favorites.json")); err != nil {
		t.Fatal(err)
	}
	if left, _ := uses.list("dev"); len(left) != 0 {
		t.Fatalf("favourites outlived their VMs: %+v", left)
	}
}

func TestWorkspaceGrantsBecomeMemberships(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	if err := os.WriteFile(path, []byte(`[{"username":"old","vmIds":[],"workspaces":["개발"],"passwordHash":"x"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	users, err := openUsers(path)
	if err != nil {
		t.Fatal(err)
	}
	if user, _, _ := users.find("old"); user.roleIn("개발") != roleMember {
		t.Fatalf("grant was lost: %+v", user)
	}
}

// testProjects covers roles and join requests against a running server. In a cluster api and gateway differ.
func testProjects(t *testing.T, origin string, api, gateway *app) {
	t.Helper()
	call := func(method, path, body, cookie string, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(path, "/api/cli/") {
			req.Header.Set("Origin", origin)
		}
		if cookie != "" {
			req.Header.Set("Cookie", sessionCookie+"="+cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, status, raw)
		}
		if cookies := res.Cookies(); len(cookies) == 1 {
			return cookies[0].Value
		}
		return string(raw)
	}
	login := func(name, password string) string {
		t.Helper()
		return call("POST", "/api/login", `{"username":"`+name+`","password":"`+password+`"}`, "", 204)
	}
	has := func(body string, want bool, text string) {
		t.Helper()
		if strings.Contains(body, text) != want {
			t.Fatalf("contains %q = %v, want %v: %s", text, !want, want, body)
		}
	}
	_, address, port := testssh.StartPassword(t, "testuser", "ssh-pass")
	vm := func(alias, project string) string {
		raw, _ := json.Marshal(map[string]any{"alias": alias, "workspace": project, "address": address, "port": port, "username": "testuser", "sshPassword": "ssh-pass"})
		return string(raw)
	}
	id := func(raw string) string {
		t.Helper()
		var item struct{ ID string }
		if err := json.Unmarshal([]byte(raw), &item); err != nil || item.ID == "" {
			t.Fatalf("no id in %s: %v", raw, err)
		}
		return item.ID
	}
	for _, name := range []string{"lead", "dev", "boss"} {
		call("POST", "/api/signup", `{"username":"`+name+`","name":"이름","phone":"010-1234-5678","organization":"팀","password":"p"}`, "", 201)
	}
	root, lead, dev, boss := login("admin", "admin-password"), login("lead", "p"), login("dev", "p"), login("boss", "p")

	// Projects are closed and hidden until an administrator opens them.
	call("POST", "/api/projects", `{"name":"결제","description":"결제 서버"}`, dev, 403)
	call("POST", "/api/projects", `{"name":"결제","description":"결제 서버"}`, root, 201)
	call("POST", "/api/projects", `{"name":"결제"}`, root, 409)
	call("POST", "/api/projects", `{"name":".."}`, root, 400)
	pay := id(call("POST", "/api/vms", vm("pay-1", "결제"), root, 201))
	secret := id(call("POST", "/api/vms", vm("secret-1", "보안"), root, 201))
	has(call("GET", "/api/projects", "", dev, 200), false, "결제")
	call("POST", "/api/requests", `{"project":"결제","reason":"개발"}`, dev, 404)

	// A project manager edits only that project.
	members := "/api/projects/결제/members"
	call("PUT", members+"/lead", `{"role":"manager","days":0}`, dev, 404)
	call("PUT", members+"/nobody", `{"role":"member","days":0}`, root, 404)
	call("PUT", members+"/lead", `{"role":"owner","days":0}`, root, 400)
	call("PUT", members+"/lead", `{"role":"manager","days":0}`, root, 204)
	list := call("GET", "/api/vms", "", lead, 200)
	has(list, true, pay)
	has(list, false, secret)
	call("PUT", "/api/projects/결제", `{"name":"결제","description":"결제 서버","accepting":true}`, lead, 200)
	call("PUT", "/api/projects/결제", `{"name":"다른 이름","accepting":true}`, lead, 403)
	call("PUT", "/api/projects/보안", `{"name":"보안","accepting":true}`, lead, 404)
	call("DELETE", "/api/projects/결제", "", lead, 403)
	extra := id(call("POST", "/api/vms", vm("pay-2", "결제"), lead, 201))
	call("POST", "/api/vms", vm("steal", "보안"), lead, 403)
	call("POST", "/api/vms", vm("steal", ""), lead, 403)
	call("PUT", "/api/vms/"+secret, vm("secret-1", "결제"), lead, 403)
	call("PUT", "/api/vms/"+extra, vm("pay-2", "보안"), lead, 403)
	call("DELETE", "/api/vms/"+secret, "", lead, 403)
	call("DELETE", "/api/vms/"+secret+"/host-key", "", lead, 403)
	call("DELETE", "/api/vms/"+extra, "", lead, 204)
	for _, path := range []string{"/api/admin/users", "/api/audit", "/api/activity", "/api/hosts/document"} {
		call("GET", path, "", lead, 403)
	}

	// Outsiders see the project, but not its servers, and join after approval.
	found := call("GET", "/api/projects", "", dev, 200)
	has(found, true, "결제 서버")
	has(found, false, "보안")
	has(found, true, `"vms":0`)
	call("GET", members, "", dev, 404)
	call("POST", "/api/requests", `{"project":"결제","reason":" "}`, dev, 400)
	call("POST", "/api/requests", `{"project":"결제","reason":"개발","days":999}`, dev, 400)
	request := "/api/requests/" + id(call("POST", "/api/requests", `{"project":"결제","reason":"배포 확인","days":7}`, dev, 201))
	call("POST", "/api/requests", `{"project":"결제","reason":"또"}`, dev, 409)
	has(call("GET", "/api/requests", "", boss, 200), false, "배포 확인")
	has(call("GET", "/api/requests", "", lead, 200), true, "배포 확인")
	call("POST", request, `{"allow":true}`, dev, 404)
	call("DELETE", request, "", boss, 404)
	call("POST", request, `{"allow":true,"days":7}`, lead, 204)
	call("POST", request, `{"allow":false}`, lead, 404)
	has(call("GET", "/api/vms", "", dev, 200), true, pay)
	call("POST", "/api/vms", vm("mine", "결제"), dev, 403)
	call("PUT", members+"/dev", `{"role":"manager","days":0}`, dev, 404)

	shell := func(cookie, vmID string) *websocket.Conn {
		t.Helper()
		ws, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(origin, "http")+"/api/vms/"+vmID+"/terminal",
			http.Header{"Origin": {origin}, "Cookie": {sessionCookie + "=" + cookie}})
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
	closed := func(ws *websocket.Conn, reason string) {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := ws.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
			t.Fatalf("shell still open after %s: %v", reason, err)
		}
	}

	// Favourites and recent connections belong to one account and only show VMs it can open.
	favorite := "/api/vms/" + pay + "/favorite"
	has(call("GET", "/api/account/servers", "", dev, 200), false, pay)
	call("PUT", favorite, "", dev, 204)
	call("PUT", favorite, "", dev, 204)
	call("PUT", "/api/vms/"+secret+"/favorite", "", dev, 404)
	call("PUT", "/api/vms/missing/favorite", "", root, 404)
	has(call("GET", "/api/account/servers", "", dev, 200), true, `"favorite":true`)
	has(call("GET", "/api/account/servers", "", dev, 200), false, `"connected"`)
	has(call("GET", "/api/account/servers", "", lead, 200), false, pay)
	shell(dev, pay).Close()
	has(call("GET", "/api/account/servers", "", dev, 200), true, `"favorite":true,"connected":"20`)
	call("DELETE", favorite, "", dev, 204)
	has(call("GET", "/api/account/servers", "", dev, 200), true, `"favorite":false,"connected":"20`)
	call("PUT", favorite, "", dev, 204)
	shell(root, pay).Close()
	has(call("GET", "/api/account/servers", "", root, 200), true, pay)

	// An environment is one of three. Editing a VM keeps its connection history.
	labelled := strings.Replace(vm("pay-1", "결제"), "{", `{"env":"prd",`, 1)
	has(call("PUT", "/api/vms/"+pay, labelled, lead, 200), true, `"env":"prd"`)
	call("PUT", "/api/vms/"+pay, strings.Replace(labelled, "prd", "live", 1), lead, 400)
	has(call("GET", "/api/vms", "", dev, 200), true, `"env":"prd"`)
	has(call("GET", "/api/account/servers", "", dev, 200), true, pay)

	// Shortcuts follow their project. Those without one are for everyone and need a system administrator.
	link := func(project, name, address string) string {
		return `{"project":"` + project + `","name":"` + name + `","url":"` + address + `"}`
	}
	call("POST", "/api/shortcuts", link("", "위키", "https://wiki.example.com"), lead, 404)
	call("POST", "/api/shortcuts", link("결제", "그라파나", "https://grafana.example.com/d/1?x=1"), dev, 404)
	call("POST", "/api/shortcuts", link("보안", "금고", "https://vault.example.com"), lead, 404)
	call("POST", "/api/shortcuts", link("없음", "금고", "https://vault.example.com"), root, 404)
	for _, address := range []string{"javascript:alert(1)", "grafana.example.com", "https://", "https://user:pw@example.com", "ftp://example.com", ""} {
		call("POST", "/api/shortcuts", link("결제", "그라파나", address), lead, 400)
	}
	call("POST", "/api/shortcuts", link("결제", " ", "https://example.com"), lead, 400)
	wiki := "/api/shortcuts/" + id(call("POST", "/api/shortcuts", link("", "위키", "https://wiki.example.com"), root, 201))
	grafana := "/api/shortcuts/" + id(call("POST", "/api/shortcuts", link("결제", "그라파나", "https://grafana.example.com/d/1?x=1"), lead, 201))
	vault := "/api/shortcuts/" + id(call("POST", "/api/shortcuts", link("보안", "금고", "https://vault.example.com"), root, 201))
	links := call("GET", "/api/shortcuts", "", dev, 200)
	has(links, true, "위키")
	has(links, true, "그라파나")
	has(links, false, "금고")
	has(links, false, `"manage":true`)
	has(call("GET", "/api/shortcuts", "", boss, 200), false, "그라파나")
	call("PUT", grafana, link("결제", "내 것", "https://example.com"), dev, 404)
	call("PUT", vault, link("결제", "내 것", "https://example.com"), lead, 404)
	call("PUT", grafana, link("보안", "그라파나", "https://example.com"), lead, 404)
	call("PUT", grafana, link("결제", "대시보드", "https://grafana.example.com"), lead, 200)
	call("DELETE", wiki, "", lead, 404)
	call("DELETE", grafana, "", dev, 404)
	call("DELETE", vault, "", root, 204)
	call("DELETE", vault, "", root, 404)

	// Renaming keeps members and their open terminals. The end of a grant closes them.
	ws := shell(dev, pay)
	call("PUT", "/api/projects/결제", `{"name":"결제 2","description":"새 이름","accepting":true}`, root, 200)
	members = "/api/projects/" + "%EA%B2%B0%EC%A0%9C%202" + "/members"
	_ = ws.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	if _, _, err := ws.ReadMessage(); err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("rename closed a valid shell: %v", err)
	}
	has(call("GET", "/api/shortcuts", "", dev, 200), true, "대시보드")
	ws = shell(dev, pay)
	past := time.Now().Add(-time.Minute)
	if err := api.users.change("dev", func(user *registeredUser) { user.Memberships[0].Expires = &past }); err != nil {
		t.Fatal(err)
	}
	gateway.closeUnavailable("", false) // the periodic check of a standalone server
	closed(ws, "the end of the grant")
	has(call("GET", "/api/vms", "", dev, 200), false, pay)
	call("GET", "/api/vms/"+pay+"/terminal", "", dev, 403)
	has(call("GET", "/api/shortcuts", "", dev, 200), false, "대시보드")
	has(call("GET", "/api/account/servers", "", dev, 200), false, pay)

	// Members can ask for more time, be extended, and leave.
	again := "/api/requests/" + id(call("POST", "/api/requests", `{"project":"결제 2","reason":"연장"}`, dev, 201))
	call("POST", again, `{"allow":false}`, lead, 204)
	call("PUT", members+"/dev", `{"role":"member","days":30}`, lead, 204)
	ws = shell(dev, pay)
	call("DELETE", members+"/lead", "", dev, 404)
	call("DELETE", members+"/dev", "", dev, 204)
	closed(ws, "leaving the project")

	// System administrators can be added. Changes apply to sessions that are already open.
	call("PUT", "/api/admin/users/boss/account", `{"admin":true}`, lead, 403)
	call("PUT", "/api/admin/users/boss/account", `{"admin":true}`, root, 204)
	has(call("GET", "/api/vms", "", boss, 200), true, secret)
	call("PUT", "/api/admin/users/boss/account", `{"disabled":true}`, boss, 400)
	call("DELETE", "/api/admin/users/boss", "", boss, 400)
	ws = shell(boss, secret)
	call("PUT", "/api/admin/users/boss/account", `{}`, root, 204)
	closed(ws, "losing the administrator role")
	call("GET", "/api/admin/users", "", boss, 403)

	// A disabled account loses its sessions and cannot sign in, even with the right password.
	call("PUT", "/api/admin/users/dev/account", `{"disabled":true}`, root, 204)
	call("GET", "/api/vms", "", dev, 401)
	call("POST", "/api/login", `{"username":"dev","password":"p"}`, "", 403)
	call("PUT", "/api/admin/users/dev/account", `{}`, root, 204)

	// A temporary password only allows choosing a new one.
	var issued struct{ Password string }
	if err := json.Unmarshal([]byte(call("POST", "/api/admin/users/lead/password", "", root, 200)), &issued); err != nil || len(issued.Password) < 12 {
		t.Fatalf("temporary password: %v", err)
	}
	call("GET", "/api/vms", "", lead, 401)
	call("POST", "/api/login", `{"username":"lead","password":"p"}`, "", 401)
	call("POST", "/api/cli/login", `{"username":"lead","password":"`+issued.Password+`"}`, "", 403)
	lead = login("lead", issued.Password)
	has(call("GET", "/api/session", "", lead, 200), true, `"mustChange":true`)
	call("GET", "/api/vms", "", lead, 403)
	call("GET", "/api/vms/"+pay+"/terminal", "", lead, 403)
	lead = call("PUT", "/api/account/password", `{"currentPassword":"`+issued.Password+`","newPassword":"n"}`, lead, 204)
	has(call("GET", "/api/vms", "", lead, 200), true, pay)

	// A project with servers stays. Deleting an empty one ends its memberships.
	path := strings.TrimSuffix(members, "/members")
	call("DELETE", path, "", root, 409)
	call("DELETE", "/api/vms/"+pay, "", lead, 204)
	call("DELETE", path, "", root, 204)
	if user, _, _ := api.users.find("lead"); len(user.Memberships) != 0 {
		t.Fatalf("membership outlived its project: %+v", user.Memberships)
	}
	links = call("GET", "/api/shortcuts", "", root, 200)
	has(links, false, "대시보드")
	has(links, true, "위키")
	if uses, err := api.uses.list("dev"); err != nil || len(uses) != 0 {
		t.Fatalf("favourites outlived their VM: %+v %v", uses, err)
	}

	// A new account with the same name starts without the old one's favourites.
	call("PUT", "/api/admin/users/boss/vms", `{"vmIds":["`+secret+`"]}`, root, 204)
	boss = login("boss", "p")
	call("PUT", "/api/vms/"+secret+"/favorite", "", boss, 204)
	call("DELETE", "/api/admin/users/boss", "", root, 204)
	if uses, err := api.uses.list("boss"); err != nil || len(uses) != 0 {
		t.Fatalf("favourites outlived their account: %+v %v", uses, err)
	}
	call("DELETE", "/api/vms/"+secret, "", root, 204)
	call("POST", "/api/projects", `{"name":"보관"}`, root, 201)
	has(call("GET", "/api/audit", "", root, 200), true, "프로젝트 참가 승인")
}
