package infra

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGroupsBecomeProjects(t *testing.T) {
	dir := t.TempDir()
	path, key := filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key")
	store, err := OpenInventory(path, key)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, maxTags)
	for index := range many {
		many[index] = fmt.Sprintf("t%d", index)
	}
	for _, vm := range []VM{{Alias: "moves"}, {Alias: "kept", Workspace: "결제"}, {Alias: "taken"}, {Alias: "tagged", Tags: []string{"개발"}},
		{Alias: "full", Workspace: "결제", Tags: many}, {Alias: "plain"}} {
		vm.Address, vm.Port, vm.Username = "127.0.0.1", 22, "tester"
		if _, err := store.Put("", vm, []byte("!")); err != nil {
			t.Fatal(err)
		}
	}
	data := store.backend.(*fileInventory).data
	groups := map[string]string{"moves": "개발", "kept": "서울", "taken": "남의 것", "tagged": "개발", "full": "서울", "plain": ungrouped}
	for index := range data.VMs {
		data.VMs[index].Group = groups[data.VMs[index].Alias]
	}
	raw, err := json.Marshal(InventoryData{VMs: data.VMs, Groups: []string{"개발", "서울", "남의 것", "빈 그룹"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if store, err = OpenInventory(path, key); err != nil {
		t.Fatal(err)
	}
	names, found, err := store.FormerGroups()
	if err != nil || !found || !slices.Equal(names, []string{"개발", "남의 것", "빈 그룹"}) {
		t.Fatalf("groups to convert: %q %v %v", names, found, err)
	}
	if err := store.MergeGroups([]string{"개발", "빈 그룹"}); err != nil {
		t.Fatal(err)
	}
	if store, err = OpenInventory(path, key); err != nil {
		t.Fatal(err)
	}
	if names, found, err := store.FormerGroups(); found || err != nil || len(names) != 0 {
		t.Fatalf("groups are left: %q %v", names, err)
	}
	vms, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, vm := range vms {
		want := map[string]string{"moves": "개발 []", "kept": "결제 [서울]", "taken": "기본 [남의 것]", "tagged": "개발 [개발]",
			"full": "결제 " + fmt.Sprint(many), "plain": "기본 []"}[vm.Alias]
		if got := fmt.Sprint(vm.Project(), " ", vm.Tags); got != want {
			t.Errorf("%s = %s, want %s", vm.Alias, got, want)
		}
		if vm.Alias == "full" && !strings.Contains(vm.Notes, "그룹: 서울") {
			t.Errorf("a group was lost: %+v", vm)
		}
		if _, password, err := store.SSHCredentials(vm.ID); err != nil || string(password) != "!" {
			t.Errorf("%s lost its password: %v", vm.Alias, err)
		}
	}
	if raw, _ = os.ReadFile(path); strings.Contains(string(raw), `"group`) {
		t.Fatalf("groups are still saved: %s", raw)
	}
}
