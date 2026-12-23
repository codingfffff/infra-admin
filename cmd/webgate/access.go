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

func (a *app) access(next http.HandlerFunc, adminOnly, browserOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
		_, session, ok := a.session(r)
		if !ok && readOnly && !browserOnly {
			session, ok = a.cliSession(r)
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "로그인이 필요합니다")
			return
		}
		if (adminOnly && session.user != "") || (!readOnly && r.Header.Get("Origin") != a.requestOrigin(r)) {
			writeError(w, http.StatusForbidden, "이 작업을 수행할 권한이 없습니다")
			return
		}
		next(w, withPrincipal(r, session))
	}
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
	if session.user == "" {
		return all, nil
	}
	user, _, err := a.users.find(session.user)
	if err != nil {
		return nil, err
	}
	vms := make([]infra.VM, 0, len(user.VMIDs))
	for _, vm := range all {
		if slices.Contains(user.VMIDs, vm.ID) || slices.Contains(user.Workspaces, workspaceName(vm)) {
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
	return nil
}

func sessionRole(user string) string {
	if user == "" {
		return "admin"
	}
	return "user"
}

func workspaceName(vm infra.VM) string {
	if vm.Workspace == "" {
		return "기본"
	}
	return vm.Workspace
}
