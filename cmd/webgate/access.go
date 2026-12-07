package main

import (
	"context"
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

func (a *app) visibleVMs(session loginSession) []infra.VM {
	all := a.store.List()
	if session.user == "" {
		return all
	}
	user, _ := a.users.find(session.user)
	vms := make([]infra.VM, 0, len(user.VMIDs))
	for _, vm := range all {
		if slices.Contains(user.VMIDs, vm.ID) || slices.Contains(user.Workspaces, workspaceName(vm)) {
			vms = append(vms, vm)
		}
	}
	return vms
}

func (a *app) mayConnect(session loginSession, vmID string) bool {
	if session.user == "" {
		return true
	}
	user, ok := a.users.find(session.user)
	if !ok {
		return false
	}
	if slices.Contains(user.VMIDs, vmID) {
		return true
	}
	for _, vm := range a.store.List() {
		if vm.ID == vmID {
			return slices.Contains(user.Workspaces, workspaceName(vm))
		}
	}
	return false
}

func (a *app) revokeUserSessions(username string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, session := range a.sessions {
		if session.user == username {
			session.cancel()
			delete(a.sessions, token)
		}
	}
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
