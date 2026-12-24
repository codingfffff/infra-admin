package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
	"github.com/Gu1llaum-3/sshm/internal/testssh"
)

// testFiles covers file transfer, server status and saved commands. TestProjects and TestCluster run it on both storages.
func testFiles(t *testing.T, origin string, gateway *app) {
	t.Helper()
	send := func(method, path string, body io.Reader, cookie string, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, origin+path, body)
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
		out, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %.300s %v", method, path, res.StatusCode, status, out, err)
		}
		if cookies := res.Cookies(); len(cookies) == 1 {
			return cookies[0].Value
		}
		return string(out)
	}
	type fields = map[string]any
	call := func(method, path string, body any, cookie string, status int) string {
		t.Helper()
		raw, _ := json.Marshal(body)
		return send(method, path, bytes.NewReader(raw), cookie, status)
	}
	root := call("POST", "/api/login", fields{"username": "admin", "password": "admin-password"}, "", 204)
	for _, name := range []string{"chief", "filer", "guest"} {
		call("POST", "/api/signup", fields{"username": name, "name": "이름", "phone": "010-1234-5678", "organization": "팀", "password": "p"}, "", 201)
	}
	call("POST", "/api/projects", fields{"name": "파일"}, root, 201)
	call("PUT", "/api/projects/파일/members/chief", fields{"role": "manager"}, root, 204)
	call("PUT", "/api/projects/파일/members/filer", fields{"role": "member"}, root, 204)
	login := func(name string) string {
		t.Helper()
		return call("POST", "/api/login", fields{"username": name, "password": "p"}, "", 204)
	}
	lead, worker, stranger := login("chief"), login("filer"), login("guest")
	_, address, port := testssh.StartPassword(t, "testuser", "target-pass")
	var vm infra.VM
	raw := call("POST", "/api/vms", fields{"alias": "files", "workspace": "파일", "address": address, "port": port, "username": "testuser", "sshPassword": "target-pass"}, lead, 201)
	if err := json.Unmarshal([]byte(raw), &vm); err != nil {
		t.Fatal(err)
	}

	// The test server serves this computer's files.
	folder := t.TempDir()
	folder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(folder, name) }
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(at(name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(at(name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write("run.sh", "old", 0750)
	if err := os.Mkdir(at("하위"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(at("run.sh"), at("link")); err != nil {
		t.Fatal(err)
	}
	files := "/api/vms/" + vm.ID + "/files"
	content := func(name string, more ...string) string {
		query := url.Values{"path": {name}}
		for _, key := range more {
			query.Set(key, "1")
		}
		return files + "/content?" + query.Encode()
	}

	// Only those who may open a terminal may see or change files.
	for _, path := range []string{files, content(at("run.sh")), "/api/vms/" + vm.ID + "/status"} {
		call("GET", path, nil, "", 401)
		call("GET", path, nil, stranger, 403)
	}
	send("PUT", content(at("new")), strings.NewReader("x"), stranger, 403)
	var listing struct {
		Path    string
		Entries []fileEntry
	}
	if err := json.Unmarshal([]byte(call("GET", files+"?path="+url.QueryEscape(folder), nil, worker, 200)), &listing); err != nil {
		t.Fatal(err)
	}
	if listing.Path != folder || len(listing.Entries) != 3 || listing.Entries[0].Name != "하위" || listing.Entries[0].Kind != "dir" ||
		!listing.Entries[1].Link || listing.Entries[1].Kind != "file" || listing.Entries[2].Size != 3 {
		t.Fatalf("listing: %+v", listing)
	}
	call("GET", files+"?path="+url.QueryEscape(at("none")), nil, worker, 404)
	if home := call("GET", files, nil, worker, 200); !strings.Contains(home, `"path":"/`) {
		t.Fatalf("home folder: %.200s", home)
	}

	if got := call("GET", content(at("run.sh")), nil, worker, 200); got != "old" {
		t.Fatalf("download: %q", got)
	}
	call("GET", content(at("하위")), nil, worker, 400)
	call("GET", content(at("none")), nil, worker, 404)

	// Uploads keep existing files unless asked, and never leave parts behind.
	send("PUT", content(at("run.sh")), strings.NewReader("new"), worker, 409)
	if read("run.sh") != "old" {
		t.Fatal("a refused upload changed the file")
	}
	send("PUT", content(at("link"), "overwrite"), strings.NewReader("new"), worker, 201)
	if info, err := os.Lstat(at("link")); err != nil || info.Mode()&os.ModeSymlink == 0 || read("run.sh") != "new" {
		t.Fatal("overwriting through a link must change the file it names")
	}
	if info, _ := os.Stat(at("run.sh")); info.Mode().Perm() != 0750 {
		t.Fatalf("permissions after an overwrite: %v", info.Mode())
	}
	large := bytes.Repeat([]byte("0123456789abcdef"), 5<<16) // 5 MiB
	send("PUT", content(at("한글 파일.bin")), bytes.NewReader(large), worker, 201)
	if got := call("GET", content(at("한글 파일.bin")), nil, worker, 200); got != string(large) {
		t.Fatalf("a large file changed on the way: %d bytes", len(got))
	}
	send("PUT", content(at("empty")), strings.NewReader(""), worker, 201)
	if got := call("GET", content(at("empty")), nil, worker, 200); got != "" {
		t.Fatalf("empty file: %q", got)
	}
	send("PUT", content(at("하위")), strings.NewReader("x"), worker, 409)
	send("PUT", content(at("none/x")), strings.NewReader("x"), worker, 404)
	send("PUT", content(at("none")+"/"), strings.NewReader("x"), worker, 400)
	// A connection that breaks off half way.
	reader, writer := io.Pipe()
	req, _ := http.NewRequest("PUT", origin+content(at("broken")), reader)
	req.Header.Set("Origin", origin)
	req.Header.Set("Cookie", sessionCookie+"="+worker)
	go func() {
		_, _ = writer.Write(large)
		_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	}()
	if res, err := http.DefaultClient.Do(req); err == nil {
		t.Fatalf("a broken upload was accepted: %s", res.Status)
	}
	waitUntil(t, "the broken upload to be removed", func() bool {
		entries, _ := os.ReadDir(folder)
		return !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
			return e.Name() == "broken" || strings.HasPrefix(e.Name(), ".infra-upload")
		}) && gateway.tasks.Load() == 0
	})

	// Taking the access away ends a transfer that is under way.
	reader, writer = io.Pipe()
	req, _ = http.NewRequest("PUT", origin+content(at("revoked")), reader)
	req.Header.Set("Origin", origin)
	req.Header.Set("Cookie", sessionCookie+"="+worker)
	done := make(chan int, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		_ = res.Body.Close()
		done <- res.StatusCode
	}()
	if _, err := writer.Write(large[:1<<20]); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the upload in the history", func() bool {
		return strings.Contains(call("GET", "/api/activity", nil, root, 200), "파일 올리기")
	})
	call("DELETE", "/api/projects/파일/members/filer", nil, root, 204)
	waitUntil(t, "the transfer to end", func() bool { return gateway.tasks.Load() == 0 })
	_ = writer.Close()
	select {
	case status := <-done:
		if status == http.StatusCreated {
			t.Fatal("an upload finished after its access was taken away")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the upload request hangs")
	}
	if _, err := os.Stat(at("revoked")); err == nil {
		t.Fatal("a revoked upload was saved")
	}
	call("GET", files, nil, worker, 403)
	call("PUT", "/api/projects/파일/members/filer", fields{"role": "member"}, root, 204)

	var status serverStatus
	if err := json.Unmarshal([]byte(call("GET", "/api/vms/"+vm.ID+"/status", nil, worker, 200)), &status); err != nil {
		t.Fatal(err)
	}
	if status.System != "Ubuntu 24.04.1 LTS" || status.CPUs != 4 || status.CPU == nil || int(*status.CPU+0.5) != 25 || len(status.Disks) != 3 {
		t.Fatalf("status: %+v", status)
	}

	// The CLI does the same with its own login.
	t.Setenv("INFRA_NETWORK", "")
	cli, err := (managed.Client{URL: origin}).SignIn(t.Context(), "chief", []byte("p"))
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	if saved, err := cli.Download(t.Context(), vm.ID, at("run.sh"), local, false); err != nil || saved != filepath.Join(local, "run.sh") {
		t.Fatalf("CLI download: %s %v", saved, err)
	}
	if _, err := cli.Download(t.Context(), vm.ID, at("run.sh"), local, false); err == nil {
		t.Fatal("the CLI replaced a local file")
	}
	if saved, err := cli.Upload(t.Context(), vm.ID, filepath.Join(local, "run.sh"), at("하위"), false); err != nil || saved != at("하위/run.sh") || read("하위/run.sh") != "new" {
		t.Fatalf("CLI upload into a folder: %s %v", saved, err)
	}
	if _, err := cli.Upload(t.Context(), vm.ID, filepath.Join(local, "run.sh"), at("하위"), false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("CLI upload over a file: %v", err)
	}
	if _, err := cli.Upload(t.Context(), vm.ID, filepath.Join(local, "run.sh"), at("하위"), true); err != nil {
		t.Fatal(err)
	}
	if status, err := cli.Status(t.Context(), vm.ID); err != nil || status.Memory == nil || status.Disks[0].Percent != 96 || status.Disks[0].Total == 0 {
		t.Fatalf("CLI status: %+v %v", status, err)
	}
	audit := call("GET", "/api/audit", nil, root, 200)
	for _, want := range []string{"파일 올리기", "파일 내려받기", "files: " + at("run.sh") + " (3B)", "5.0MB"} {
		if !strings.Contains(audit, want) {
			t.Fatalf("audit log has no %q", want)
		}
	}

	// Saved commands: personal, for a project and for everyone.
	save := func(body fields, cookie string, status int) string {
		t.Helper()
		var saved savedCommand
		_ = json.Unmarshal([]byte(call("POST", "/api/commands", body, cookie, status)), &saved)
		return "/api/commands/" + saved.ID
	}
	list := func(cookie string) string { return call("GET", "/api/commands", nil, cookie, 200) }
	own := save(fields{"mine": true, "name": "내 것", "command": "df -h"}, worker, 201)
	setup := save(fields{"mine": true, "name": "설치 관리자 것", "command": "id"}, root, 201)
	shared := save(fields{"project": "파일", "name": "재시작", "command": "sudo systemctl restart app"}, lead, 201)
	all := save(fields{"name": "모두", "command": "uptime"}, root, 201)
	save(fields{"project": "파일", "name": "x", "command": "x"}, worker, 404)
	save(fields{"name": "x", "command": "x"}, lead, 404)
	save(fields{"mine": true, "name": "x", "command": "a\nb"}, worker, 400)
	if got := list(worker); !strings.Contains(got, "내 것") || !strings.Contains(got, "재시작") || !strings.Contains(got, "모두") || strings.Contains(got, "설치 관리자") {
		t.Fatalf("commands of a member: %s", got)
	}
	if got := list(stranger); strings.Contains(got, "내 것") || strings.Contains(got, "재시작") || !strings.Contains(got, "모두") {
		t.Fatalf("commands of an stranger: %s", got)
	}
	if got := list(root); strings.Contains(got, "내 것") || !strings.Contains(got, "설치 관리자") {
		t.Fatalf("commands of the administrator: %s", got)
	}
	call("PUT", own, fields{"mine": true, "name": "x", "command": "x"}, lead, 404)
	call("DELETE", own, nil, root, 404)
	call("DELETE", shared, nil, worker, 404)
	call("PUT", shared, fields{"mine": true, "name": "x", "command": "x"}, worker, 404)
	call("PUT", own, fields{"mine": true, "name": "디스크", "command": "df -hT"}, worker, 200)
	call("PUT", "/api/projects/파일", fields{"name": "파일 2"}, root, 200)
	if got := list(worker); !strings.Contains(got, "df -hT") || !strings.Contains(got, `"파일 2"`) {
		t.Fatalf("commands after a rename: %s", got)
	}
	call("DELETE", "/api/admin/users/filer", nil, root, 204)
	call("POST", "/api/signup", fields{"username": "filer", "name": "다른", "phone": "010-1234-5678", "organization": "팀", "password": "p"}, "", 201)
	if got := list(login("filer")); strings.Contains(got, "df -hT") {
		t.Fatalf("a new account inherited commands: %s", got)
	}
	call("DELETE", all, nil, root, 204)
	call("DELETE", setup, nil, root, 204)
	call("DELETE", "/api/vms/"+vm.ID, nil, root, 204)
	call("DELETE", "/api/projects/파일 2", nil, root, 204)
	if got := strings.TrimSpace(list(root)); got != "[]" {
		t.Fatalf("commands outlived their project: %s", got)
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestParseStatus(t *testing.T) {
	status := parseStatus(testssh.Status)
	if status.Uptime != 93784 || len(status.Load) != 3 || status.Memory.Used != 2000000<<10 || status.Swap != nil || status.Kernel == "" {
		t.Fatalf("status: %+v", status)
	}
	var disks []string
	for _, disk := range status.Disks {
		disks = append(disks, disk.Mount)
	}
	if !slices.Equal(disks, []string{"/var/lib/my data", "/", "/srv/nas"}) {
		t.Fatalf("disks: %q", disks)
	}
	// An old kernel, and output that ends early.
	status = parseStatus("@cpu\n2\ncpu  1 2 3 4\n@memory\nMemTotal: 100 kB\nMemFree: 10 kB\nBuffers: 20 kB\nCached: 30 kB\n@disk\nFilesystem")
	if status.CPU != nil || status.CPUs != 2 || status.Memory.Used != 40<<10 || status.Disks != nil {
		t.Fatalf("partial status: %+v", status)
	}
	if status = parseStatus("garbage\n@load\nx y z\n@disk\n% %\n"); status.Load != nil || status.Disks != nil {
		t.Fatalf("garbage: %+v", status)
	}
}

// giveGroups rewrites a saved inventory as an earlier version would have left it.
func giveGroups(t *testing.T, path string, groups map[string]string, names ...string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data infra.InventoryData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	for index := range data.VMs {
		data.VMs[index].Group = groups[data.VMs[index].Alias]
	}
	data.Groups = names
	if raw, err = json.Marshal(data); err == nil {
		err = os.WriteFile(path, raw, 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Turning groups into projects must not give anybody a VM, or take one away.
func TestAdoptGroupsKeepsAccess(t *testing.T) {
	dir := t.TempDir()
	path, key := filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key")
	store, err := infra.OpenInventory(path, key)
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for alias, project := range map[string]string{"api": "", "db": "", "pay": "결제"} {
		vm, err := store.Put("", infra.VM{Alias: alias, Workspace: project, Address: "127.0.0.1", Port: 22, Username: "u"}, []byte("p"))
		if err != nil {
			t.Fatal(err)
		}
		ids[alias] = vm.ID
	}
	giveGroups(t, path, map[string]string{"api": "개발", "db": "결제", "pay": "서울"}, "개발", "결제", "서울", "예비")
	a := &app{}
	if a.store, err = infra.OpenInventory(path, key); err != nil {
		t.Fatal(err)
	}
	if a.users, err = openUsers(filepath.Join(dir, "users.json")); err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string][]membership{"base": {{Project: defaultProject, Role: roleManager}}, "pay": {{Project: "결제", Role: roleMember}}, "none": nil} {
		user := registeredUser{userProfile: userProfile{Username: name, Memberships: list}, Hash: "x"}
		if err := a.users.register(user); err != nil {
			t.Fatal(err)
		}
	}
	sealed, err := a.store.Seal(alertChannel{ID: "1"}.context(), []byte("https://chat.example.com/x"))
	if err != nil {
		t.Fatal(err)
	}
	a.alerts.data.Channels = []alertChannel{{ID: "1", Project: defaultProject, Name: "채널", URL: sealed}}
	access := func() string {
		t.Helper()
		vms, err := a.store.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, name := range []string{"base", "pay", "none"} {
			user, _, err := a.users.find(name)
			if err != nil {
				t.Fatal(err)
			}
			for _, alias := range []string{"api", "db", "pay"} {
				vm := vms[slices.IndexFunc(vms, hasID(ids[alias]))]
				out = append(out, name+":"+alias+"="+user.roleIn(workspaceName(vm)))
			}
		}
		return strings.Join(out, " ")
	}
	before := access()
	for range 2 { // The second run finds nothing to do.
		if err := a.adoptGroups(); err != nil {
			t.Fatal(err)
		}
		if after := access(); after != before {
			t.Fatalf("access changed:\n%s\n%s", before, after)
		}
	}
	vms, _ := a.store.List()
	found := make(map[string]infra.VM)
	for _, vm := range vms {
		found[vm.Alias] = vm
	}
	if found["api"].Workspace != "개발" || found["db"].Workspace != "" || !slices.Equal(found["db"].Tags, []string{"결제"}) || !slices.Equal(found["pay"].Tags, []string{"서울"}) {
		t.Fatalf("converted VMs: %+v", found)
	}
	if data, _ := a.projects.read(); len(data.Projects) != 2 {
		t.Fatalf("projects: %+v", data.Projects)
	}
	channels := a.alerts.data.Channels
	if len(channels) != 3 || channels[1].Project != "개발" {
		t.Fatalf("alert channels: %+v", channels)
	}
	if address, err := a.openAlertURL(channels[1]); err != nil || address != "https://chat.example.com/x" {
		t.Fatalf("copied channel: %q %v", address, err)
	}
	if len(a.audit.entries) != 1 {
		t.Fatalf("audit: %+v", a.audit.entries)
	}
}
