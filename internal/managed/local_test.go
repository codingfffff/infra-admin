package managed

import (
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
	if got, err := LoadLocalCLI(); err != nil || got != login {
		t.Fatalf("explicit login was ignored: %+v %v", got, err)
	}
}
