package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebAdminSetupAndPasswordChange(t *testing.T) {
	const original = "한"
	replacement := strings.Repeat("가", 27) + " !"
	path := filepath.Join(t.TempDir(), "admin.json")
	credentials, err := openAdmin(path)
	if err != nil || credentials.Username != "" {
		t.Fatalf("new install already has a generated account: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("new install already has a credentials file: %v", err)
	}
	a := &app{
		admin: credentials, adminFile: path, origin: "http://127.0.0.1:8788",
		sessions: make(map[string]loginSession),
	}
	handler := a.routes()
	call := func(method, route, data string, cookie *http.Cookie, remote, origin, forwarded string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, a.origin+route, strings.NewReader(data))
		req.RemoteAddr = remote
		req.Header.Set("Origin", origin)
		if forwarded != "" {
			req.Header.Set("X-Forwarded-For", forwarded)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	local := func(method, route, data string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		var cookie *http.Cookie
		if len(cookies) != 0 {
			cookie = cookies[0]
		}
		return call(method, route, data, cookie, "127.0.0.1:45000", a.origin, "")
	}
	assertStatus := func(res *httptest.ResponseRecorder, status int) {
		t.Helper()
		if res.Code != status {
			t.Fatalf("expected HTTP %d, received %d: %s", status, res.Code, res.Body)
		}
	}
	setup := local("GET", "/api/setup", "")
	assertStatus(setup, http.StatusOK)
	var status map[string]bool
	if err := json.Unmarshal(setup.Body.Bytes(), &status); err != nil || !status["required"] || !status["available"] {
		t.Fatalf("first-run setup not available: %s", setup.Body)
	}
	registration := `{"username":"my-admin","password":"` + original + `"}`
	assertStatus(call("POST", "/api/setup", registration, nil, "203.0.113.1:45000", a.origin, ""), http.StatusForbidden)
	assertStatus(call("POST", "/api/setup", registration, nil, "127.0.0.1:45000", a.origin, "203.0.113.1"), http.StatusForbidden)
	assertStatus(call("POST", "/api/setup", registration, nil, "127.0.0.1:45000", "https://other.example", ""), http.StatusForbidden)
	first := local("POST", "/api/setup", registration)
	assertStatus(first, http.StatusNoContent)
	assertStatus(local("POST", "/api/setup", registration), http.StatusConflict)
	cookies := first.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("registration did not issue a browser session")
	}
	oldCookie := cookies[0]
	assertStatus(local("GET", "/api/session", "", oldCookie), http.StatusOK)

	rotation := `{"currentPassword":"` + original + `","newPassword":"` + replacement + `"}`
	assertStatus(local("PUT", "/api/account/password", rotation), http.StatusUnauthorized)
	assertStatus(local("PUT", "/api/account/password", strings.Replace(rotation, original, "incorrect", 1), oldCookie), http.StatusUnauthorized)
	updated := local("PUT", "/api/account/password", rotation, oldCookie)
	assertStatus(updated, http.StatusNoContent)
	assertStatus(local("GET", "/api/session", "", oldCookie), http.StatusUnauthorized)
	cookies = updated.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("password change did not refresh the browser session")
	}
	assertStatus(local("GET", "/api/session", "", cookies[0]), http.StatusOK)
	assertStatus(local("POST", "/api/login", registration), http.StatusUnauthorized)
	assertStatus(local("POST", "/api/login", strings.Replace(registration, original, replacement+"?", 1)), http.StatusUnauthorized)
	assertStatus(local("POST", "/api/login", strings.Replace(registration, original, replacement, 1)), http.StatusNoContent)

	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(replacement)) || bytes.Contains(raw, []byte(original)) {
		t.Fatalf("credentials were not stored as a hash: %v", err)
	}
	reopened, err := openAdmin(path)
	if err != nil || reopened.Username != "my-admin" || !matchesPassword(reopened.Hash, []byte(replacement)) {
		t.Fatalf("updated credentials could not be read after restart: %v", err)
	}
}
