package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

var errNotManaged = errors.New("관리하는 프로젝트의 서버만 편집할 수 있습니다")

// editVMs changes the same fields of several VMs, all or none. A field left out stays as it is on each VM.
func (a *app) editVMs(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IDs        []string `json:"ids"`
		Workspace  *string  `json:"workspace"`
		Group      *string  `json:"group"`
		Env        *string  `json:"env"`
		Owner      *string  `json:"owner"`
		AddTags    []string `json:"addTags"`
		RemoveTags []string `json:"removeTags"`
	}
	if err := readSizedJSON(w, r, &input, 256<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slices.Sort(input.IDs)
	input.IDs = slices.Compact(input.IDs)
	var fields []string
	for _, field := range []struct {
		name string
		set  bool
	}{{"프로젝트", input.Workspace != nil}, {"그룹", input.Group != nil}, {"환경", input.Env != nil}, {"담당자", input.Owner != nil},
		{"태그", len(input.AddTags)+len(input.RemoveTags) > 0}} {
		if field.set {
			fields = append(fields, field.name)
		}
	}
	if len(input.IDs) == 0 || len(fields) == 0 {
		writeError(w, http.StatusBadRequest, "편집할 서버와 바꿀 항목을 선택하세요")
		return
	}
	session := requestPrincipal(r)
	if input.Workspace != nil {
		name := strings.TrimSpace(*input.Workspace)
		if name == defaultProject {
			name = ""
		}
		input.Workspace = &name
		if !session.account.manages(workspaceName(infra.VM{Workspace: name})) {
			writeError(w, http.StatusForbidden, "관리하는 프로젝트로만 옮길 수 있습니다")
			return
		}
	}
	for index, tag := range input.RemoveTags {
		input.RemoveTags[index] = strings.TrimSpace(tag)
	}
	var aliases []string
	err := a.store.Edit(input.IDs, func(vm *infra.VM) error {
		if !session.account.manages(workspaceName(*vm)) {
			return errNotManaged
		}
		aliases = append(aliases, vm.Alias)
		for _, field := range []struct {
			target *string
			value  *string
		}{{&vm.Workspace, input.Workspace}, {&vm.Group, input.Group}, {&vm.Env, input.Env}, {&vm.Owner, input.Owner}} {
			if field.value != nil {
				*field.target = *field.value
			}
		}
		vm.Tags = slices.DeleteFunc(slices.Clone(vm.Tags), func(tag string) bool { return slices.Contains(input.RemoveTags, tag) })
		vm.Tags = append(vm.Tags, input.AddTags...)
		return nil
	})
	if errors.Is(err, errNotManaged) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if input.Workspace != nil {
		a.closeUnavailable("", false)
	}
	slices.Sort(aliases)
	a.record(session.user, "VM 일괄 수정", strings.Join(fields, ", ")+": "+strings.Join(aliases, ", "))
	w.WriteHeader(http.StatusNoContent)
}
