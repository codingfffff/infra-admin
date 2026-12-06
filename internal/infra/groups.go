package infra

import (
	"errors"
	"slices"
	"strings"
)

func (s *Inventory) Groups() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string{}, s.groups...)
}

// PutGroup creates an empty group or renames a group and its VMs in one write.
func (s *Inventory) PutGroup(previous, name string) (string, error) {
	name = strings.TrimSpace(name)
	if !validLabel(name) || name == ungrouped {
		return "", &ValidationError{errors.New("그룹 이름은 1~48자로 입력하세요. ‘미분류’는 기본 그룹입니다")}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.Index(s.groups, previous)
	if previous != "" && index < 0 {
		return "", ErrGroupNotFound
	}
	if previous == name {
		return name, nil
	}
	if slices.Contains(s.groups, name) {
		return "", ErrGroupConflict
	}
	groups := slices.Clone(s.groups)
	if previous == "" {
		return name, s.save(s.vms, append(groups, name))
	}
	groups[index] = name
	return name, s.save(moveGroupVMs(s.vms, previous, name), groups)
}

// DeleteGroup removes a group and moves its VMs to the default group in one write.
func (s *Inventory) DeleteGroup(name string) error {
	if name == ungrouped {
		return &ValidationError{errors.New("기본 그룹 ‘미분류’는 삭제할 수 없습니다")}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.Index(s.groups, name)
	if index < 0 {
		return ErrGroupNotFound
	}
	groups := slices.Delete(slices.Clone(s.groups), index, index+1)
	return s.save(moveGroupVMs(s.vms, name, ungrouped), groups)
}

func moveGroupVMs(vms []record, previous, name string) []record {
	vms = slices.Clone(vms)
	for index := range vms {
		if vms[index].Group == previous {
			vms[index].Group = name
		}
	}
	return vms
}
