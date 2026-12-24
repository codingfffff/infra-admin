package main

import (
	"crypto/sha256"
	"fmt"
	"github.com/Gu1llaum-3/sshm/internal/infra"
	"net/http"
)

func personalAlias(user, id string) string {
	sum := sha256.Sum256([]byte(user + "\x00" + id))
	return fmt.Sprintf("p-%x", sum[:24])
}
func (a *app) personalID(user, id string) (string, error) {
	if a.personal == nil {
		return "", nil
	}
	alias := personalAlias(user, id)
	vms, err := a.personal.List()
	for _, vm := range vms {
		if vm.Alias == alias {
			return vm.ID, nil
		}
	}
	return "", err
}

func (a *app) deletePersonal(user string) error {
	vms, err := a.store.List()
	if err != nil {
		return err
	}
	a.personalMu.Lock()
	defer a.personalMu.Unlock()
	for _, vm := range vms {
		key, err := a.personalID(user, vm.ID)
		if err == nil && key != "" {
			err = a.personal.Delete(key)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *app) savePersonal(w http.ResponseWriter, r *http.Request) {
	s := requestPrincipal(r)
	id := r.PathValue("id")
	if !a.mayConnect(s, id) {
		writeError(w, 403, "서버 권한이 필요합니다")
		return
	}
	a.personalMu.Lock()
	defer a.personalMu.Unlock()
	key, err := a.personalID(s.user, id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if r.Method == "DELETE" {
		if key != "" {
			if err := a.personal.Delete(key); err != nil {
				writeStoreError(w, err)
				return
			}
		}
		w.WriteHeader(204)
		return
	}
	var input struct{ Username, Password, Auth, SSHKey, SSHPassphrase string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	secret, err := sshSecret(input.Auth, input.Password, input.SSHKey, input.SSHPassphrase)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer clear(secret)
	if len(secret) == 0 {
		writeError(w, 400, "SSH 계정과 비밀번호 또는 키를 입력하세요")
		return
	}
	vm, pw, err := a.store.SSHCredentials(id)
	clear(pw)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	_, err = a.personal.PutPersonal(key, infra.VM{Alias: personalAlias(s.user, id), Address: vm.Address, Port: vm.Port, Jump: vm.Jump, Username: input.Username, Auth: input.Auth, SkipHosts: true}, secret)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(204)
}
