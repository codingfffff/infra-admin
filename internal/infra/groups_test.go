package infra

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestGroupsPersistWithLegacyVMs(t *testing.T) {
	dir := t.TempDir()
	path, key := filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key")
	open := func() *Inventory {
		t.Helper()
		store, err := OpenInventory(path, key)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	groups := func(store *Inventory) []string {
		t.Helper()
		names, err := store.Groups()
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	store := open()
	vm, err := store.Put("", VM{Alias: "db", Group: "개발", Address: "127.0.0.1", Port: 22, Username: "tester"}, []byte("!"))
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(store.backend.(*fileInventory).data.VMs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	store = open()
	if !slices.Equal(groups(store), []string{"개발"}) {
		t.Fatalf("existing VM group missing: %v", groups(store))
	}
	if _, err := store.PutGroup("", "빈 그룹"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutGroup("개발", " 운영 "); err != nil {
		t.Fatal(err)
	}
	store = open()
	if !slices.Equal(groups(store), []string{"운영", "빈 그룹"}) {
		t.Fatalf("saved groups did not survive reopen: %v", groups(store))
	}
	updated, password, err := store.SSHCredentials(vm.ID)
	defer clear(password)
	if err != nil || updated.Group != "운영" || string(password) != "!" {
		t.Fatalf("VM group or credentials did not survive the rename: %v", err)
	}
	for _, group := range []string{"운영", "빈 그룹"} {
		if err := store.DeleteGroup(group); err != nil {
			t.Fatal(err)
		}
	}
	store = open()
	if len(groups(store)) != 0 {
		t.Fatalf("deleted groups survived reopen: %v", groups(store))
	}
	moved, savedPassword, err := store.SSHCredentials(vm.ID)
	defer clear(savedPassword)
	if err != nil || moved.Group != ungrouped || string(savedPassword) != "!" {
		t.Fatalf("group deletion did not preserve VM and credentials: %v", err)
	}
}
