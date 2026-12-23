package infra

import (
	"errors"
	"slices"
	"strings"
)

func (s *Inventory) Groups() ([]string, error) {
	data, err := s.backend.Read()
	return append([]string{}, data.Groups...), err
}

// PutGroup creates an empty group or renames a group and its VMs in one write.
func (s *Inventory) PutGroup(previous, name string) (string, error) {
	name = strings.TrimSpace(name)
	if !validLabel(name) || name == ungrouped {
		return "", &ValidationError{errors.New("그룹 이름은 1~48자로 입력하세요. ‘미분류’는 기본 그룹입니다")}
	}
	err := s.update(func(data *InventoryData) error {
		index := slices.Index(data.Groups, previous)
		if previous != "" && index < 0 {
			return ErrGroupNotFound
		}
		if previous == name {
			return errUnchanged
		}
		if slices.Contains(data.Groups, name) {
			return ErrGroupConflict
		}
		if previous == "" {
			data.Groups = append(data.Groups, name)
			return nil
		}
		data.Groups[index] = name
		moveGroupVMs(data.VMs, previous, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// DeleteGroup removes a group and moves its VMs to the default group in one write.
func (s *Inventory) DeleteGroup(name string) error {
	if name == ungrouped {
		return &ValidationError{errors.New("기본 그룹 ‘미분류’는 삭제할 수 없습니다")}
	}
	return s.update(func(data *InventoryData) error {
		index := slices.Index(data.Groups, name)
		if index < 0 {
			return ErrGroupNotFound
		}
		data.Groups = slices.Delete(data.Groups, index, index+1)
		moveGroupVMs(data.VMs, name, ungrouped)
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

func moveGroupVMs(vms []Record, previous, name string) {
	for index := range vms {
		if vms[index].Group == previous {
			vms[index].Group = name
		}
	}
}
