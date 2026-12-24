package infra

import (
	"slices"
	"strings"
)

// Earlier versions sorted VMs into groups next to projects. Groups are now projects, and saved groups are converted once.

const ungrouped = "미분류"

func (r Record) formerGroup() string {
	if r.Group == ungrouped || r.Group == r.Project() {
		return ""
	}
	return r.Group
}

// FormerGroups names the groups that could become projects: those of VMs without a project, and empty ones.
func (s *Inventory) FormerGroups() (names []string, found bool, err error) {
	data, err := s.backend.Read()
	if err != nil {
		return nil, false, err
	}
	found = len(data.Groups) != 0
	used := make(map[string]bool)
	for _, vm := range data.VMs {
		found = found || vm.formerGroup() != ""
		used[vm.Group] = true
		if vm.Workspace == "" && vm.formerGroup() != "" {
			names = append(names, vm.Group)
		}
	}
	for _, name := range data.Groups {
		if !used[name] && name != ungrouped {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), found, nil
}

// MergeGroups moves VMs without a project into the project named after their group, when it is one of projects.
// Every other group stays on its VMs as a tag, so that no VM changes its project unexpectedly.
func (s *Inventory) MergeGroups(projects []string) error {
	return s.update(func(data *InventoryData) error {
		for index := range data.VMs {
			vm := &data.VMs[index]
			group := vm.formerGroup()
			vm.Group = ""
			switch {
			case group == "":
			case vm.Workspace == "" && slices.Contains(projects, group):
				vm.Workspace = group
			case slices.Contains(vm.Tags, group):
			case len(vm.Tags) < maxTags:
				vm.Tags = append(slices.Clone(vm.Tags), group)
			default:
				vm.Notes = strings.TrimSpace(vm.Notes + "\n그룹: " + group)
			}
		}
		data.Groups = nil
		return nil
	})
}

// MoveWorkspace puts the selected VMs into another workspace in one write.
func (s *Inventory) MoveWorkspace(selected func(VM) bool, name string) error {
	return s.update(func(data *InventoryData) error {
		changed := false
		for index := range data.VMs {
			if selected(data.VMs[index].VM) {
				data.VMs[index].Workspace = name
				changed = true
			}
		}
		if !changed {
			return errUnchanged
		}
		return nil
	})
}
