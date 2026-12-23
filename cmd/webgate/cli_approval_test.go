package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
)

func TestCLIApproval(t *testing.T) {
	store, err := infra.OpenInventory(t.TempDir()+"/vms.json", t.TempDir()+"/ssh.key")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{store: store, sessions: make(map[string]loginSession)}
	web := httptest.NewServer(a.routes())
	defer web.Close()
	a.origin = web.URL
	token, _ := a.issueSession(httptest.NewRecorder(), false, "", "", 0)
	testCLIApproval(t, web.URL, &http.Cookie{Name: sessionCookie, Value: token})
}

// testCLIApproval runs the whole browser login against a server where cookie is a signed-in browser.
func testCLIApproval(t *testing.T, address string, cookie *http.Cookie) {
	t.Helper()
	ctx := t.Context()
	browser := func(method, path, body string, cookie *http.Cookie, status int) string {
		t.Helper()
		req, err := http.NewRequest(method, address+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", address)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var raw json.RawMessage
		_ = json.NewDecoder(res.Body).Decode(&raw)
		if res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, status, raw)
		}
		return string(raw)
	}
	start := func() managed.Approval {
		t.Helper()
		approval, err := managed.Client{URL: address}.RequestApproval(ctx)
		if err != nil || !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(approval.Code) {
			t.Fatalf("approval %q: %v", approval.Code, err)
		}
		return approval
	}
	wait := func(approval managed.Approval) (managed.Client, error) {
		return managed.Client{URL: address}.AwaitApproval(ctx, approval, 5*time.Millisecond)
	}
	const requests = "/api/account/cli-requests/"

	first := start()
	browser("GET", requests+first.Code, "", nil, 401)
	browser("POST", requests+first.Code, `{"allow":true}`, nil, 401)
	browser("POST", "/api/cli/token", `{"secret":"`+first.Secret+`"}`, cookie, 403)
	if shown := browser("GET", requests+strings.ToLower(first.Code), "", cookie, 200); strings.Contains(shown, first.Secret) {
		t.Fatal("the browser learned the CLI's secret")
	}
	browser("GET", requests+"AAAA-AAAA", "", cookie, 404)
	waiting := first
	waiting.ExpiresIn = 0
	if _, err := wait(waiting); err == nil {
		t.Fatal("logged in without approval")
	}
	browser("POST", requests+first.Code, `{"allow":true}`, cookie, 204)
	browser("POST", requests+first.Code, `{"allow":false}`, cookie, 404)
	client, err := wait(first)
	if err != nil || client.Role != "admin" || client.Verify(ctx) != nil {
		t.Fatalf("approved login: %+v %v", client.Role, err)
	}
	if _, err := wait(first); err == nil {
		t.Fatal("one approval gave two logins")
	}

	denied := start()
	browser("POST", requests+denied.Code, `{"allow":false}`, cookie, 204)
	if _, err := wait(denied); err == nil || !strings.Contains(err.Error(), "거절") {
		t.Fatalf("denied login: %v", err)
	}

	var devices []cliDevice
	if err := json.Unmarshal([]byte(browser("GET", "/api/account/devices", "", cookie, 200)), &devices); err != nil {
		t.Fatal(err)
	}
	if len(devices) != 1 || devices[0].Device == "" || time.Until(devices[0].Expires) < 29*24*time.Hour {
		t.Fatalf("devices: %+v", devices)
	}
	browser("DELETE", "/api/account/devices/"+devices[0].ID, "", cookie, 204)
	if err := client.Verify(ctx); err != managed.ErrLoginRequired {
		t.Fatalf("disconnected device: %v", err)
	}
}
