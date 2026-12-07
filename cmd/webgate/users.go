package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

type userProfile struct {
	Workspaces   []string `json:"workspaces,omitempty"`
	Username     string   `json:"username"`
	Name         string   `json:"name"`
	Phone        string   `json:"phone"`
	Organization string   `json:"organization"`
	VMIDs        []string `json:"vmIds"`
}

type registeredUser struct {
	userProfile
	Hash string `json:"passwordHash"`
}

type userStore struct {
	mu   sync.RWMutex
	path string
	data map[string]registeredUser
}

var (
	errDuplicateUser = errors.New("이미 사용 중인 아이디입니다")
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
	var records []registeredUser
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	for _, user := range records {
		store.data[user.Username] = user
	}
	return store, nil
}

func (s *userStore) find(name string) (registeredUser, bool) {
	if s == nil {
		return registeredUser{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	user, ok := s.data[name]
	return user, ok
}

func (s *userStore) list() []userProfile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	users := make([]userProfile, 0, len(s.data))
	for _, user := range s.data {
		users = append(users, user.userProfile)
	}
	slices.SortFunc(users, func(a, b userProfile) int { return strings.Compare(a.Username, b.Username) })
	return users
}

func (s *userStore) register(user registeredUser) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[user.Username]; exists {
		return errDuplicateUser
	}
	return s.saveLocked(user)
}

func (s *userStore) updateGrants(name string, ids []string, spaces *[]string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.data[name]
	if !ok {
		return false, errUserNotFound
	}
	removed := slices.ContainsFunc(user.VMIDs, func(id string) bool { return !slices.Contains(ids, id) })
	if spaces != nil {
		removed = removed || slices.ContainsFunc(user.Workspaces, func(name string) bool { return !slices.Contains(*spaces, name) })
		user.Workspaces = *spaces
	}
	user.VMIDs = ids
	return removed, s.saveLocked(user)
}

func (s *userStore) updateHash(name, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	user, ok := s.data[name]
	if !ok {
		return errUserNotFound
	}
	user.Hash = hash
	return s.saveLocked(user)
}

func (s *userStore) saveLocked(user registeredUser) error {
	users := make([]registeredUser, 0, len(s.data)+1)
	for name, item := range s.data {
		if name != user.Username {
			users = append(users, item)
		}
	}
	users = append(users, user)
	slices.SortFunc(users, func(a, b registeredUser) int { return strings.Compare(a.Username, b.Username) })
	data, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	if err := infra.WriteAtomic(s.path, append(data, '\n'), 0600); err != nil {
		return err
	}
	s.data[user.Username] = user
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
		Phone: strings.TrimSpace(input.Phone), Organization: strings.TrimSpace(input.Organization), VMIDs: []string{},
	}
	safeText := func(value string) bool {
		return value != "" && utf8.RuneCountInString(value) <= 100 &&
			strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) == -1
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
	if !safeText(user.Name) || !safeText(user.Organization) || !validPhone.MatchString(user.Phone) || digits < 7 || digits > 15 {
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
	if a.admin.Username == "" || a.users == nil {
		writeError(w, http.StatusConflict, "관리자 초기 설정이 필요합니다")
		return
	}
	if strings.EqualFold(a.admin.Username, user.Username) {
		writeError(w, http.StatusConflict, errDuplicateUser.Error())
		return
	}
	if _, exists := a.users.find(user.Username); exists {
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
	writeJSON(w, http.StatusOK, a.users.list())
}

func (a *app) updateUserGrants(w http.ResponseWriter, r *http.Request) {
	var input struct{ VMIDs, Workspaces *[]string }
	if err := readSizedJSON(w, r, &input, 512<<10); err != nil || input.VMIDs == nil {
		writeError(w, http.StatusBadRequest, "접속을 허용할 VM 목록을 확인하세요")
		return
	}
	knownSpaces := make(map[string]bool)
	known := make(map[string]bool)
	for _, vm := range a.store.List() {
		knownSpaces[workspaceName(vm)] = true
		known[vm.ID] = true
	}
	if input.Workspaces != nil {
		for _, space := range *input.Workspaces {
			if !knownSpaces[space] {
				writeError(w, 400, "작업 공간을 확인하세요")
				return
			}
		}
	}
	ids := make([]string, 0, len(*input.VMIDs))
	for _, id := range *input.VMIDs {
		if !known[id] {
			writeError(w, http.StatusBadRequest, "존재하지 않는 VM이 포함되어 있습니다")
			return
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	name := r.PathValue("username")
	removed, err := a.users.updateGrants(name, ids, input.Workspaces)
	switch {
	case errors.Is(err, errUserNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeStoreError(w, err)
	default:
		if removed {
			a.revokeUserSessions(name)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
