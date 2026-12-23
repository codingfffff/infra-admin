package managed

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestExplicitLoginReplacesLocalCredential(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SSHM_MANAGED_LOCAL_CONFIG", filepath.Join(dir, "local-cli.json"))
	t.Setenv("SSHM_MANAGED_CONFIG", filepath.Join(dir, "managed.json"))
	t.Setenv("SSHM_MANAGED_TOKEN", "")
	t.Setenv("SSHM_MANAGED_TOKEN_FILE", "")
	local, err := ProvisionLocalCLI(DefaultURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Client{URL: "https://infra.example.com", Token: "remote"}).Save(); err != nil {
		t.Fatal(err)
	}
	if kept, err := readLocalProfile(filepath.Join(dir, "local-cli.json")); err != nil || kept != local {
		t.Fatalf("login to another server removed the local credential: %v", err)
	}
	login := Client{URL: DefaultURL, Token: "session", Role: "admin"}
	if err := login.Save(); err != nil {
		t.Fatal(err)
	}
	if got, err := preferredProfile(); err != nil || got != login {
		t.Fatalf("explicit login was ignored: %+v %v", got, err)
	}
}

// The files a replaced standalone server leaves behind: its credential next to a newer login for the same address.
func TestStaleLocalCredentialDoesNotHideLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer valid" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"role":"admin"}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	t.Setenv("SSHM_MANAGED_LOCAL_CONFIG", filepath.Join(dir, "local-cli.json"))
	t.Setenv("SSHM_MANAGED_CONFIG", filepath.Join(dir, "managed.json"))
	t.Setenv("SSHM_MANAGED_TOKEN", "")
	t.Setenv("SSHM_MANAGED_TOKEN_FILE", "")
	login := Client{URL: server.URL, Token: "valid", Role: "admin"}
	if err := login.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionLocalCLI(server.URL); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLocalCLI(t.Context()); err != nil || got != login {
		t.Fatalf("login = %+v, %v", got, err)
	}
	if err := (Client{URL: "https://other.example.com", Token: "x"}).Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadLocalCLI(t.Context()); err == nil {
		t.Fatal("accepted an expired login")
	}
}
