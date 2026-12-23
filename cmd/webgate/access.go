package main

import (
	"context"
	"log"
	"net/http"
	"slices"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

type sessionContextKey struct{}

func requestPrincipal(r *http.Request) loginSession {
	return r.Context().Value(sessionContextKey{}).(loginSession)
}

func withPrincipal(r *http.Request, session loginSession) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, session))
}

func (a *app) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return a.access(next, false, false)
}

func (a *app) requireWebAdmin(next http.HandlerFunc) http.HandlerFunc {
	return a.access(next, true, true)
}

// requireBrowser refuses CLI tokens, so a CLI cannot approve or manage other devices.
func (a *app) requireBrowser(next http.HandlerFunc) http.HandlerFunc {
	return a.access(next, false, true)
}

func (a *app) access(next http.HandlerFunc, adminOnly, browserOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
		_, session, ok := a.session(r)
		if !ok && readOnly && !browserOnly {
			session, ok = a.cliSession(r)
		}
		if ok {
			var err error
			if session.account, ok, err = a.account(session.user); err != nil {
				writeStoreError(w, err)
				return
			}
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "로그인이 필요합니다")
			return
		}
		if (adminOnly && !session.account.Admin) || (!readOnly && r.Header.Get("Origin") != a.requestOrigin(r)) {
			writeError(w, http.StatusForbidden, "이 작업을 수행할 권한이 없습니다")
			return
		}
		if session.account.MustChange && r.URL.Path != "/api/session" && r.URL.Path != "/api/account/password" {
			writeError(w, http.StatusForbidden, "임시 비밀번호를 먼저 변경하세요")
			return
		}
		next(w, withPrincipal(r, session))
	}
}

// account loads who a session belongs to. The administrator created at setup has no name here and always exists.
// Reading it on every request makes a changed role or a disabled account count at once.
func (a *app) account(name string) (userProfile, bool, error) {
	if name == "" {
		return userProfile{Admin: true}, true, nil
	}
	user, ok, err := a.users.find(name)
	return user.userProfile, ok && !user.Disabled, err
}

func (a *app) visibleVMs(session loginSession) ([]infra.VM, error) {
	all, err := a.store.List()
	if err != nil {
		return nil, err
	}
	return a.permitted(session, all)
}

// permitted selects the VMs that a session may open.
func (a *app) permitted(session loginSession, all []infra.VM) ([]infra.VM, error) {
	account, ok, err := a.account(session.user)
	if err != nil {
		return nil, err
	}
	vms := []infra.VM{}
	for _, vm := range all {
		if ok && !account.MustChange && (account.Admin || slices.Contains(account.VMIDs, vm.ID) || account.roleIn(workspaceName(vm)) != "") {
			vms = append(vms, vm)
		}
	}
	return vms, nil
}

func hasID(id string) func(infra.VM) bool {
	return func(vm infra.VM) bool { return vm.ID == id }
}

func (a *app) mayConnect(session loginSession, vmID string) bool {
	if session.user == "" {
		return true
	}
	vms, err := a.visibleVMs(session)
	if err != nil {
		log.Printf("접속 권한 확인 실패: %v", err)
		return false
	}
	return slices.ContainsFunc(vms, hasID(vmID))
}

func (a *app) revokeUserSessions(username string) error {
	if a.cluster != nil {
		return a.cluster.revokeUser(username)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, session := range a.sessions {
		if session.user == username {
			session.cancel()
			delete(a.sessions, token)
		}
	}
	for id, request := range a.approvals {
		if request.Status == "approved" && request.User == username {
			delete(a.approvals, id)
		}
	}
	return nil
}

func sessionRole(account userProfile) string {
	if account.Admin {
		return "admin"
	}
	return "user"
}

// cliRole describes a login to the CLI, which decides nothing from it.
func (a *app) cliRole(user string) string {
	account, _, _ := a.account(user)
	return sessionRole(account)
}

func workspaceName(vm infra.VM) string {
	if vm.Workspace == "" {
		return defaultProject
	}
	return vm.Workspace
}
