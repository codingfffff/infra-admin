package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

type userProfile struct {
	Username     string       `json:"username"`
	Name         string       `json:"name"`
	Phone        string       `json:"phone"`
	Organization string       `json:"organization"`
	VMIDs        []string     `json:"vmIds"`
	Memberships  []membership `json:"memberships"`
	Admin        bool         `json:"admin"`
	Disabled     bool         `json:"disabled"`
	MustChange   bool         `json:"mustChange"` // signed in with a temporary password
	LastLogin    *time.Time   `json:"lastLogin,omitempty"`
}

type registeredUser struct {
	userProfile
	Hash string `json:"passwordHash"`
}

type userStore struct {
	db   *cluster // nil when accounts are kept in the local file
	mu   sync.RWMutex
	path string
	data map[string]registeredUser
}

var (
	errDuplicateUser = errors.New("이미 사용 중인 아이디입니다")
	errOwnAccount    = errors.New("본인 계정은 다른 시스템 관리자가 변경할 수 있습니다")
	errUserNotFound  = errors.New("사용자 계정을 찾을 수 없습니다")
	validPhone       = regexp.MustCompile(`^\+?[0-9() -]{7,24}$`)
)

func openUsers(path string) (*userStore, error) {
	store := &userStore{path: path, data: make(map[string]registeredUser)}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	var records []struct {
		registeredUser
		Workspaces []string `json:"workspaces"` // written before projects had roles
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	for _, user := range records {
		for _, name := range user.Workspaces {
			user.Memberships = setMembership(user.Memberships, membership{Project: name, Role: roleMember})
		}
		store.data[user.Username] = user.registeredUser
	}
	return store, nil
}

func (s *userStore) find(name string) (registeredUser, bool, error) {
	if s == nil {
		return registeredUser{}, false, nil
	}
	if s.db != nil {
		found, err := s.db.users("WHERE username = $1", name)
		if err != nil || len(found) == 0 {
			return registeredUser{}, false, err
		}
		return found[0], true, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	user, ok := s.data[name]
	return user, ok, nil
}

func (s *userStore) list() ([]userProfile, error) {
	if s.db != nil {
		records, err := s.db.users("ORDER BY username")
		users := make([]userProfile, 0, len(records))
		for _, user := range records {
			users = append(users, user.userProfile)
		}
		return users, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	users := make([]userProfile, 0, len(s.data))
	for _, user := range s.data {
		users = append(users, user.userProfile)
	}
	slices.SortFunc(users, func(a, b userProfile) int { return strings.Compare(a.Username, b.Username) })
	return users, nil
}

func (s *userStore) register(user registeredUser) error {
	if s.db != nil {
		return s.db.insertUser(user)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[user.Username]; exists {
		return errDuplicateUser
	}
	return s.saveLocked(user)
}

func (s *userStore) updateGrants(name string, ids []string) (removed bool, err error) {
	err = s.change(name, func(user *registeredUser) {
		removed = slices.ContainsFunc(user.VMIDs, func(id string) bool { return !slices.Contains(ids, id) })
		user.VMIDs = ids
	})
	return removed, err
}

func (s *userStore) updateHash(name, hash string, temporary bool) error {
	return s.change(name, func(user *registeredUser) { user.Hash, user.MustChange = hash, temporary })
}

func (s *userStore) change(name string, change func(*registeredUser)) error {
	if s.db != nil {
		return s.db.changeUser(name, change)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.data[name]
	if !ok {
		return errUserNotFound
	}
	change(&user)
	return s.saveLocked(user)
}

func (s *userStore) delete(name string) error {
	if s.db != nil {
		return s.db.deleteUser(name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[name]; !ok {
		return errUserNotFound
	}
	next := maps.Clone(s.data)
	delete(next, name)
	return s.writeLocked(next)
}

func (s *userStore) saveLocked(user registeredUser) error {
	next := maps.Clone(s.data)
	next[user.Username] = user
	return s.writeLocked(next)
}

func (s *userStore) writeLocked(next map[string]registeredUser) error {
	users := slices.Collect(maps.Values(next))
	if users == nil {
		users = []registeredUser{}
	}
	slices.SortFunc(users, func(a, b registeredUser) int { return strings.Compare(a.Username, b.Username) })
	data, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	if err := infra.WriteAtomic(s.path, append(data, '\n'), 0600); err != nil {
		return err
	}
	s.data = next
	return nil
}

func (a *app) signup(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "허용된 주소에서 요청하세요")
		return
	}
	var input struct {
		Username, Name, Phone, Organization, Password string
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	user := userProfile{
		Username: strings.ToLower(strings.TrimSpace(input.Username)), Name: strings.TrimSpace(input.Name),
		Phone: strings.TrimSpace(input.Phone), Organization: strings.TrimSpace(input.Organization), VMIDs: []string{}, Memberships: []membership{},
	}
	digits := 0
	for _, digit := range user.Phone {
		if '0' <= digit && digit <= '9' {
			digits++
		}
	}
	if !validUsername.MatchString(user.Username) {
		writeError(w, http.StatusBadRequest, errAdminUsername.Error())
		return
	}
	if !safeText(user.Name, 100) || !safeText(user.Organization, 100) || !validPhone.MatchString(user.Phone) || digits < 7 || digits > 15 {
		writeError(w, http.StatusBadRequest, "이름, 소속과 전화번호를 확인하세요")
		return
	}
	if input.Password == "" {
		writeError(w, http.StatusBadRequest, errAdminPassword.Error())
		return
	}
	if !a.loginMu.TryLock() {
		writeError(w, http.StatusTooManyRequests, "잠시 후 다시 가입하세요")
		return
	}
	defer a.loginMu.Unlock()
	admin, err := a.currentAdmin()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if admin.Username == "" || a.users == nil {
		writeError(w, http.StatusConflict, "관리자 초기 설정이 필요합니다")
		return
	}
	if strings.EqualFold(admin.Username, user.Username) {
		writeError(w, http.StatusConflict, errDuplicateUser.Error())
		return
	}
	if _, exists, err := a.users.find(user.Username); err != nil {
		writeStoreError(w, err)
		return
	} else if exists {
		writeError(w, http.StatusConflict, errDuplicateUser.Error())
		return
	}
	password := []byte(input.Password)
	defer clear(password)
	hash, err := hashPassword(password)
	if err == nil {
		err = a.users.register(registeredUser{userProfile: user, Hash: hash})
	}
	switch {
	case errors.Is(err, errDuplicateUser):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeStoreError(w, err)
	default:
		writeJSON(w, http.StatusCreated, map[string]bool{"registered": true})
	}
}

func (a *app) listUsers(w http.ResponseWriter, _ *http.Request) {
	users, err := a.users.list()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (a *app) updateUserGrants(w http.ResponseWriter, r *http.Request) {
	var input struct{ VMIDs *[]string }
	if err := readSizedJSON(w, r, &input, 512<<10); err != nil || input.VMIDs == nil {
		writeError(w, http.StatusBadRequest, "접속을 허용할 서버 목록을 확인하세요")
		return
	}
	known := make(map[string]bool)
	vms, err := a.store.List()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	for _, vm := range vms {
		known[vm.ID] = true
	}
	ids := make([]string, 0, len(*input.VMIDs))
	for _, id := range *input.VMIDs {
		if !known[id] {
			writeError(w, http.StatusBadRequest, "존재하지 않는 서버가 포함되어 있습니다")
			return
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	name := r.PathValue("username")
	removed, err := a.users.updateGrants(name, ids)
	switch {
	case errors.Is(err, errUserNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeStoreError(w, err)
	default:
		if removed {
			if err := a.revokeUserSessions(name); err != nil {
				writeStoreError(w, err)
				return
			}
		}
		a.record(requestPrincipal(r).user, "접속 권한 변경", fmt.Sprintf("%s (VM %d개)", name, len(ids)))
		w.WriteHeader(http.StatusNoContent)
	}
}

// deleteUser also removes the personal SSH credentials and favourites, which a later account with the same name must not inherit.
func (a *app) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("username")
	if name == requestPrincipal(r).user {
		writeError(w, http.StatusBadRequest, errOwnAccount.Error())
		return
	}
	_, exists, err := a.users.find(name)
	if err == nil && !exists {
		writeError(w, http.StatusNotFound, errUserNotFound.Error())
		return
	}
	if err == nil {
		err = a.users.delete(name)
	}
	if err == nil {
		err = a.revokeUserSessions(name)
	}
	if err == nil {
		err = a.deletePersonal(name)
	}
	if err == nil {
		err = a.uses.forgetUser(name)
	}
	if err == nil { // A later account with the same name must not inherit a request or saved commands either.
		err = a.projects.update(func(data *projectData) error {
			data.Requests = slices.DeleteFunc(data.Requests, func(q joinRequest) bool { return q.Username == name && q.Status == "pending" })
			data.Commands = slices.DeleteFunc(data.Commands, func(c savedCommand) bool { return c.Mine && c.User == name })
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(requestPrincipal(r).user, "계정 삭제", name)
	w.WriteHeader(http.StatusNoContent)
}

// updateAccount changes the system role and whether the account may sign in.
func (a *app) updateAccount(w http.ResponseWriter, r *http.Request) {
	var input struct{ Admin, Disabled bool }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	session, name := requestPrincipal(r), r.PathValue("username")
	if name == session.user {
		writeError(w, http.StatusBadRequest, errOwnAccount.Error())
		return
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	var before userProfile
	err := a.users.change(name, func(user *registeredUser) {
		before = user.userProfile
		user.Admin, user.Disabled = input.Admin, input.Disabled
	})
	if err == nil && input.Disabled && !before.Disabled {
		err = a.revokeUserSessions(name)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.closeUnavailable("", false)
	if before.Admin != input.Admin {
		action := "시스템 관리자 해제"
		if input.Admin {
			action = "시스템 관리자 지정"
		}
		a.record(session.user, action, name)
	}
	if before.Disabled != input.Disabled {
		action := "계정 사용 재개"
		if input.Disabled {
			action = "계정 사용 중지"
		}
		a.record(session.user, action, name)
	}
	w.WriteHeader(http.StatusNoContent)
}

// resetPassword issues a password that only allows choosing a new one.
func (a *app) resetPassword(w http.ResponseWriter, r *http.Request) {
	session, name := requestPrincipal(r), r.PathValue("username")
	if name == session.user {
		writeError(w, http.StatusBadRequest, errOwnAccount.Error())
		return
	}
	password := rand.Text()[:16]
	hash, err := hashPassword([]byte(password))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if err = a.users.updateHash(name, hash, true); err == nil {
		err = a.revokeUserSessions(name)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(session.user, "임시 비밀번호 발급", name)
	writeJSON(w, http.StatusOK, map[string]string{"password": password})
}
