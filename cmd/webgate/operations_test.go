package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/testssh"

	"github.com/gorilla/websocket"
)

// testOperations covers jump hosts, editing several VMs and alerts. TestProjects and TestCluster run it on both storages.
func testOperations(t *testing.T, origin string, gateway *app) {
	t.Helper()
	call := func(method, path string, body any, cookie string, status int) string {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(method, origin+path, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		if cookie != "" {
			req.Header.Set("Cookie", sessionCookie+"="+cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, status, out)
		}
		if cookies := res.Cookies(); len(cookies) == 1 {
			return cookies[0].Value
		}
		return string(out)
	}
	type fields = map[string]any
	login := func(name, password string) string {
		t.Helper()
		return call("POST", "/api/login", fields{"username": name, "password": password}, "", 204)
	}
	root := login("admin", "admin-password")
	for _, name := range []string{"ops", "viewer"} {
		call("POST", "/api/signup", fields{"username": name, "name": "이름", "phone": "010-1234-5678", "organization": "팀", "password": "p"}, "", 201)
	}
	for _, name := range []string{"앱", "망"} {
		call("POST", "/api/projects", fields{"name": name}, root, 201)
	}
	call("PUT", "/api/projects/앱/members/ops", fields{"role": "manager"}, root, 204)
	call("PUT", "/api/projects/앱/members/viewer", fields{"role": "member"}, root, 204)
	ops, viewer := login("ops", "p"), login("viewer", "p")

	_, address, port := testssh.StartPassword(t, "testuser", "target-pass")
	_, _, jumpPort := testssh.StartPassword(t, "jumper", "jump-pass")
	target := func(alias, project, jump string) fields {
		return fields{"alias": alias, "workspace": project, "address": address, "port": port, "username": "testuser", "sshPassword": "target-pass", "jump": jump}
	}
	with := func(base fields, changes fields) fields {
		out := fields{}
		for _, from := range []fields{base, changes} {
			for key, value := range from {
				out[key] = value
			}
		}
		return out
	}
	create := func(body fields, cookie string) infra.VM {
		t.Helper()
		var vm infra.VM
		if err := json.Unmarshal([]byte(call("POST", "/api/vms", body, cookie, 201)), &vm); err != nil {
			t.Fatal(err)
		}
		return vm
	}
	bastionBody := fields{"alias": "bastion", "workspace": "망", "address": address, "port": jumpPort, "username": "jumper", "sshPassword": "jump-pass"}
	bastion := create(bastionBody, root)
	check := func(id, want string) {
		t.Helper()
		if got := gateway.checkVM(context.Background(), id); got != want {
			t.Fatalf("check = %s, want %s", got, want)
		}
	}
	terminal := func(cookie, id string) string {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(origin, "http")+"/api/vms/"+id+"/terminal",
			http.Header{"Origin": {origin}, "Cookie": {sessionCookie + "=" + cookie}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, first, err := ws.ReadMessage()
		if err != nil || !strings.Contains(string(first), `"ready"`) {
			return string(first)
		}
		_ = ws.WriteMessage(websocket.BinaryMessage, []byte("hostname\n"))
		_, out, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	// Only someone who manages the jump host may send connections through it.
	call("POST", "/api/vms", target("inner", "앱", bastion.ID), ops, 403)
	inner := create(target("inner", "앱", bastion.ID), root)
	check(inner.ID, "ok")
	if out := terminal(viewer, inner.ID); out != "test-vm\n" {
		t.Fatalf("shell through the jump host: %q", out)
	}
	call("GET", "/api/vms/"+bastion.ID+"/terminal", nil, viewer, 403)
	kept := target("inner", "앱", bastion.ID)
	delete(kept, "sshPassword")
	call("PUT", "/api/vms/"+inner.ID, with(kept, fields{"notes": "메모"}), ops, 200)
	call("PUT", "/api/vms/"+inner.ID, with(target("inner", "앱", bastion.ID), fields{"address": "10.0.0.1"}), ops, 403)
	call("PUT", "/api/vms/"+inner.ID, with(kept, fields{"jump": ""}), ops, 400) // A new route needs the password again.

	// One hop, never itself, and a jump host in use stays.
	outer := create(target("outer", "앱", ""), ops)
	call("PUT", "/api/vms/"+outer.ID, target("outer", "앱", outer.ID), ops, 400)
	call("PUT", "/api/vms/"+outer.ID, target("outer", "앱", inner.ID), ops, 400)
	call("PUT", "/api/vms/"+outer.ID, target("outer", "앱", "missing"), root, 400)
	call("PUT", "/api/vms/"+bastion.ID, with(bastionBody, fields{"jump": outer.ID}), root, 409)
	call("DELETE", "/api/vms/"+bastion.ID, nil, root, 409)

	// A personal login uses the same route, and is not sent over a changed one.
	call("PUT", "/api/vms/"+inner.ID+"/personal", fields{"username": "testuser", "password": "target-pass"}, viewer, 204)
	if out := terminal(viewer, inner.ID); out != "test-vm\n" {
		t.Fatalf("personal login through the jump host: %q", out)
	}
	call("PUT", "/api/vms/"+inner.ID, target("inner", "앱", ""), root, 200)
	call("GET", "/api/vms/"+inner.ID+"/terminal", nil, viewer, 409)
	call("PUT", "/api/vms/"+inner.ID, target("inner", "앱", bastion.ID), root, 200)

	// Failures name the hop that failed.
	call("PUT", "/api/vms/"+bastion.ID, with(bastionBody, fields{"sshPassword": "wrong"}), root, 200)
	check(inner.ID, "jump_failed")
	if out := terminal(root, inner.ID); !strings.Contains(out, "점프 호스트 bastion에 연결하지 못했습니다") {
		t.Fatalf("message for a failed jump host: %s", out)
	}
	call("PUT", "/api/vms/"+bastion.ID, bastionBody, root, 200)
	closedPort := httptest.NewServer(nil)
	unused := closedPort.Listener.Addr().String()
	closedPort.Close()
	var free int
	_ = json.Unmarshal([]byte(unused[strings.LastIndex(unused, ":")+1:]), &free)
	call("PUT", "/api/vms/"+inner.ID, with(target("inner", "앱", bastion.ID), fields{"port": free}), root, 200)
	check(inner.ID, "jump_route")
	call("PUT", "/api/vms/"+inner.ID, target("inner", "앱", bastion.ID), root, 200)

	// Several VMs change together or not at all.
	list := func(cookie string) map[string]infra.VM {
		t.Helper()
		var vms []infra.VM
		if err := json.Unmarshal([]byte(call("GET", "/api/vms", nil, cookie, 200)), &vms); err != nil {
			t.Fatal(err)
		}
		found := make(map[string]infra.VM)
		for _, vm := range vms {
			found[vm.Alias] = vm
		}
		return found
	}
	both := []string{inner.ID, outer.ID}
	call("PUT", "/api/vms", fields{"ids": both, "env": "prd", "group": "새 그룹", "owner": "운영팀", "addTags": []string{"api", "seoul"}}, ops, 204)
	call("PUT", "/api/vms", fields{"ids": both, "removeTags": []string{"api"}}, ops, 204)
	for _, alias := range []string{"inner", "outer"} {
		vm := list(ops)[alias]
		if vm.Env != "prd" || vm.Group != "새 그룹" || vm.Owner != "운영팀" || !slices.Equal(vm.Tags, []string{"seoul"}) || vm.Workspace != "앱" {
			t.Fatalf("edited VM: %+v", vm)
		}
	}
	if vm := list(ops)["inner"]; vm.Notes != "" || vm.Jump != bastion.ID {
		t.Fatalf("fields that were not chosen changed: %+v", vm)
	}
	check(inner.ID, "ok") // The saved password and server key survive.
	call("PUT", "/api/vms", fields{"ids": both, "env": "dev"}, viewer, 403)
	call("PUT", "/api/vms", fields{"ids": []string{outer.ID, bastion.ID}, "env": "dev"}, ops, 403)
	call("PUT", "/api/vms", fields{"ids": both, "workspace": "망"}, ops, 403)
	call("PUT", "/api/vms", fields{"ids": append(both, "missing"), "env": "dev"}, ops, 404)
	call("PUT", "/api/vms", fields{"ids": both, "env": "live"}, ops, 400)
	call("PUT", "/api/vms", fields{"ids": both}, ops, 400)
	call("PUT", "/api/vms", fields{"ids": []string{}, "env": "dev"}, ops, 400)
	if vm := list(ops)["outer"]; vm.Env != "prd" {
		t.Fatalf("a refused edit was partly saved: %+v", vm)
	}

	// Channels belong to administrators, and their address never comes back.
	alertRetryDelay = time.Millisecond
	var refusing atomic.Int32
	messages := make(chan string, 16)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refusing.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/all", http.StatusTemporaryRedirect)
			return
		}
		var body struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		messages <- r.URL.Path + " " + body.Text
	}))
	defer hook.Close()
	received := func() []string {
		var out []string
		for len(messages) > 0 {
			out = append(out, <-messages)
		}
		slices.Sort(out)
		return out
	}
	channel := func(name, project, path string) string {
		t.Helper()
		var view alertChannelView
		raw := call("POST", "/api/alerts", fields{"name": name, "project": project, "url": hook.URL + path}, root, 201)
		if err := json.Unmarshal([]byte(raw), &view); err != nil || view.Host != "127.0.0.1" || strings.Contains(raw, path) {
			t.Fatalf("channel: %s %v", raw, err)
		}
		return "/api/alerts/" + view.ID
	}
	call("GET", "/api/alerts", nil, ops, 403)
	call("POST", "/api/alerts", fields{"name": "x", "url": hook.URL}, ops, 403)
	call("POST", "/api/alerts", fields{"name": "x", "url": "file:///etc/passwd"}, root, 400)
	call("POST", "/api/alerts", fields{"name": "x", "project": "없음", "url": hook.URL}, root, 404)
	all, network := channel("전체", "", "/all"), channel("망", "망", "/network")
	moved := channel("이동", "망", "/moved")
	call("POST", moved+"/test", nil, root, 502)
	call("DELETE", moved, nil, root, 204)
	call("POST", all+"/test", nil, root, 204)
	call("PUT", all, fields{"name": "모두"}, root, 200)
	call("POST", all+"/test", nil, root, 204)
	if got := received(); len(got) != 2 || !strings.HasPrefix(got[1], "/all ") {
		t.Fatalf("test messages: %q", got)
	}
	if raw := call("GET", "/api/alerts", nil, root, 200); strings.Contains(raw, "/all") || !strings.Contains(raw, `"lastSent"`) || !strings.Contains(raw, "모두") {
		t.Fatalf("channels: %s", raw)
	}

	// One failed check is ignored. The second alerts once, a recovery alerts once.
	vms := []infra.VM{list(root)["inner"], list(root)["bastion"]}
	review := func(innerStatus, bastionStatus string) []string {
		t.Helper()
		err := gateway.reviewIncidents(context.Background(), vms, map[string]vmCheck{inner.ID: {Status: innerStatus}, bastion.ID: {Status: bastionStatus}})
		if err != nil {
			t.Fatal(err)
		}
		return received()
	}
	quiet := func(got []string) {
		t.Helper()
		if len(got) != 0 {
			t.Fatalf("unexpected alert: %q", got)
		}
	}
	quiet(review("timeout", "ok"))
	quiet(review("ok", "ok"))
	quiet(review("timeout", "ok"))
	quiet(review("", ""))
	if raw := call("GET", "/api/incidents", nil, root, 200); strings.TrimSpace(raw) != "[]" {
		t.Fatalf("incident after one failure: %s", raw)
	}
	refusing.Store(2)
	if got := review("timeout", "refused"); len(got) != 1 || !strings.Contains(got[0], "• inner (앱, 운영): 시간 초과") || strings.Contains(got[0], "bastion") {
		t.Fatalf("alert: %q", got)
	}
	if got := review("auth_failed", "refused"); len(got) != 2 || !strings.Contains(got[0], "bastion (망): 연결 거부") || strings.Contains(got[0], "inner") {
		t.Fatalf("alert by project: %q", got)
	}
	quiet(review("auth_failed", "refused"))
	raw := call("GET", "/api/incidents", nil, viewer, 200)
	if !strings.Contains(raw, `"status":"auth_failed"`) || strings.Contains(raw, "bastion") {
		t.Fatalf("incidents of a member: %s", raw)
	}
	if got := review("ok", "refused"); len(got) != 1 || !strings.Contains(got[0], "1분 만에 복구") {
		t.Fatalf("recovery: %q", got)
	}
	if raw = call("GET", "/api/incidents", nil, viewer, 200); !strings.Contains(raw, `"ended"`) {
		t.Fatalf("ended incident: %s", raw)
	}

	// Channels follow their project. An unreachable service is reported without its address.
	call("PUT", "/api/projects/망", fields{"name": "망 2"}, root, 200)
	if raw = call("GET", "/api/alerts", nil, root, 200); !strings.Contains(raw, `"망 2"`) {
		t.Fatalf("channel after a rename: %s", raw)
	}
	hook.Close()
	if raw = call("POST", network+"/test", nil, root, 502); strings.Contains(raw, "/network") {
		t.Fatalf("error shows the address: %s", raw)
	}
	call("DELETE", network, nil, ops, 403)
	for _, id := range []string{inner.ID, outer.ID, bastion.ID} {
		call("DELETE", "/api/vms/"+id, nil, root, 204)
	}
	vms = nil
	quiet(review("", ""))
	if raw = call("GET", "/api/incidents", nil, root, 200); strings.Count(raw, `"ended"`) != 2 {
		t.Fatalf("incident of a deleted VM: %s", raw)
	}
	call("DELETE", "/api/projects/망 2", nil, root, 204)
	if raw = call("GET", "/api/alerts", nil, root, 200); strings.Contains(raw, "망 2") {
		t.Fatalf("channel outlived its project: %s", raw)
	}
	call("DELETE", all, nil, root, 204)
	call("DELETE", all, nil, root, 404)
	raw = call("GET", "/api/audit", nil, root, 200)
	for _, want := range []string{"VM 일괄 수정", "그룹, 환경, 담당자, 태그: inner, outer", "알림 채널 등록", "알림 채널 삭제"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("audit log has no %q", want)
		}
	}
}

func TestAlertText(t *testing.T) {
	events := make([]vmEvent, 25)
	for index := range events {
		events[index].vm = infra.VM{Alias: "vm", Workspace: "<!channel> @everyone [x](https://example.com)"}
		events[index].incident.Status = "timeout"
	}
	text := alertText(events, "https://infra.example.com")
	if strings.ContainsAny(text, "<>@[") || !strings.Contains(text, "접속 실패 25대") || len([]rune(text)) > 1900 {
		t.Fatalf("message: %s", text)
	}
	for minutes, want := range map[int]string{0: "1분", 59: "59분", 125: "2시간 5분", 1500: "1일 1시간"} {
		if got := durationText(time.Duration(minutes) * time.Minute); got != want {
			t.Fatalf("%d minutes = %s", minutes, got)
		}
	}
}
