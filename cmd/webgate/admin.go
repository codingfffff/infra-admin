package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"

	"golang.org/x/crypto/bcrypt"
)

const (
	defaultAdmin       = "admin"
	longPasswordPrefix = "sha256:"
)

var validUsername = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{2,63}$`)

type adminCredentials struct {
	Username string `json:"username"`
	Hash     string `json:"passwordHash"`
}

func adminPath() string {
	return envOr("SSHM_WEB_ADMIN_FILE", filepath.Join(filepath.Dir(inventoryPath()), "admin.json"))
}

func inventoryPath() string {
	return envOr("SSHM_WEB_DATA_FILE", filepath.Join("sshm-web-data", "vms.json"))
}

func openAdmin(path string) (adminCredentials, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return adminCredentials{}, nil
	}
	if err != nil {
		return adminCredentials{}, err
	}
	var admin adminCredentials
	if err := json.Unmarshal(data, &admin); err != nil {
		return adminCredentials{}, fmt.Errorf("관리자 계정 설정 읽기: %w", err)
	}
	if _, err := bcrypt.Cost([]byte(strings.TrimPrefix(admin.Hash, longPasswordPrefix))); err != nil || !validUsername.MatchString(admin.Username) {
		return adminCredentials{}, errors.New("관리자 계정 설정이 올바르지 않습니다. set-admin으로 다시 설정하세요")
	}
	return admin, nil
}

var (
	errAdminUsername = errors.New("아이디는 영문 또는 숫자로 시작하는 3~64자의 영문, 숫자, _, -, ., @를 사용하세요")
	errAdminPassword = errors.New("비밀번호를 입력하세요")
)

// Encode passwords above bcrypt's input limit without truncating them.
func longPasswordInput(password []byte) []byte {
	sum := sha256.Sum256(password)
	return base64.RawStdEncoding.AppendEncode(nil, sum[:])
}

func hashPassword(password []byte) (string, error) {
	if len(password) == 0 {
		return "", errAdminPassword
	}
	prefix := ""
	if len(password) > 72 {
		prefix = longPasswordPrefix
		password = longPasswordInput(password)
		defer clear(password)
	}
	hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	return prefix + string(hash), err
}

func matchesPassword(hash string, password []byte) bool {
	if actual, ok := strings.CutPrefix(hash, longPasswordPrefix); ok {
		if len(password) <= 72 {
			return false
		}
		hash, password = actual, longPasswordInput(password)
		defer clear(password)
	}
	return len(password) <= 72 && bcrypt.CompareHashAndPassword([]byte(hash), password) == nil
}

func saveAdmin(path, username string, password []byte) (adminCredentials, error) {
	if !validUsername.MatchString(username) {
		return adminCredentials{}, errAdminUsername
	}
	hash, err := hashPassword(password)
	if err != nil {
		return adminCredentials{}, err
	}
	admin := adminCredentials{Username: username, Hash: hash}
	data, err := json.MarshalIndent(admin, "", "  ")
	if err != nil {
		return adminCredentials{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return adminCredentials{}, err
	}
	return admin, infra.WriteAtomic(path, append(data, '\n'), 0600)
}

func setAdmin(args []string) error {
	username := defaultAdmin
	if len(args) > 1 {
		return errors.New("사용법: webgate set-admin [아이디]")
	}
	if len(args) == 1 {
		username = args[0]
	}
	users, err := openUsers(filepath.Join(filepath.Dir(adminPath()), "users.json"))
	if err != nil {
		return err
	}
	if _, exists := users.find(strings.ToLower(username)); exists {
		return errDuplicateUser
	}
	password, err := infra.PromptPassword("새 관리자 비밀번호")
	if err != nil {
		return err
	}
	defer clear(password)
	confirm, err := infra.PromptPassword("비밀번호 확인")
	if err != nil {
		return err
	}
	defer clear(confirm)
	if string(password) != string(confirm) {
		return errors.New("입력한 비밀번호가 일치하지 않습니다")
	}
	if _, err := saveAdmin(adminPath(), username, password); err != nil {
		return err
	}
	fmt.Printf("관리자 계정 %s을(를) 저장했습니다. 실행 중인 서버는 재시작하세요.\n", username)
	return nil
}

func (a *app) authenticate(w http.ResponseWriter, r *http.Request, onSuccess func(string)) {
	var input struct {
		Username string
		Password string
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.loginMu.TryLock() {
		writeError(w, http.StatusTooManyRequests, "잠시 후 다시 로그인하세요")
		return
	}
	defer a.loginMu.Unlock()
	if a.admin.Username == "" {
		writeError(w, http.StatusConflict, "먼저 관리자 계정을 등록하세요")
		return
	}
	name := strings.ToLower(strings.TrimSpace(input.Username))
	if strings.EqualFold(name, a.admin.Username) {
		if a.verifyPassword(w, a.admin.Hash, input.Password) {
			onSuccess("")
		}
		return
	}
	user, _ := a.users.find(name)
	if a.verifyPassword(w, user.Hash, input.Password) {
		onSuccess(name)
	}
}

// verifyPassword requires loginMu, which also serializes password changes and session creation.
func (a *app) verifyPassword(w http.ResponseWriter, hash, value string) bool {
	if time.Now().Before(a.retryAfter) {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "로그인이 여러 번 실패했습니다. 잠시 후 다시 시도하세요")
		return false
	}
	password := []byte(value)
	defer clear(password)
	if matchesPassword(hash, password) {
		a.failures = 0
		return true
	}
	a.failures++
	if a.failures >= 5 {
		a.retryAfter = time.Now().Add(10 * time.Second)
		a.failures = 0
	}
	writeError(w, http.StatusUnauthorized, "아이디 또는 비밀번호를 확인하세요")
	return false
}

func (a *app) canWebSetup(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback() && strings.HasPrefix(a.requestOrigin(r), "http://") &&
		r.Header.Get("Forwarded") == "" && r.Header.Get("X-Forwarded-For") == "" &&
		r.Header.Get("X-Forwarded-Host") == "" && r.Header.Get("X-Forwarded-Proto") == ""
}

func (a *app) setupStatus(w http.ResponseWriter, r *http.Request) {
	a.loginMu.Lock()
	required := a.admin.Username == ""
	a.loginMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"required": required, "available": required && a.canWebSetup(r)})
}

func (a *app) setupAdmin(w http.ResponseWriter, r *http.Request) {
	if !a.canWebSetup(r) || r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "서버를 실행한 컴퓨터에서 관리자 계정을 등록하세요")
		return
	}
	var input struct{ Username, Password string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.admin.Username != "" {
		writeError(w, http.StatusConflict, "관리자 계정이 이미 등록되어 있습니다")
		return
	}
	if a.replaceAdmin(w, strings.TrimSpace(input.Username), input.Password) {
		a.startWebSession(w, r, "")
	}
}

func (a *app) changePassword(w http.ResponseWriter, r *http.Request) {
	var input struct{ CurrentPassword, NewPassword string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	name := requestPrincipal(r).user
	if name == "" {
		if !a.verifyPassword(w, a.admin.Hash, input.CurrentPassword) ||
			!a.replaceAdmin(w, a.admin.Username, input.NewPassword) {
			return
		}
	} else {
		user, ok := a.users.find(name)
		if !ok || !a.verifyPassword(w, user.Hash, input.CurrentPassword) {
			return
		}
		password := []byte(input.NewPassword)
		defer clear(password)
		if len(password) == 0 {
			writeError(w, http.StatusBadRequest, errAdminPassword.Error())
			return
		}
		hash, err := hashPassword(password)
		if err == nil {
			err = a.users.updateHash(name, hash)
		}
		if err != nil {
			writeStoreError(w, err)
			return
		}
	}
	a.revokeUserSessions(name)
	a.startWebSession(w, r, name)
}

func (a *app) replaceAdmin(w http.ResponseWriter, name, value string) bool {
	password := []byte(value)
	defer clear(password)
	admin, err := saveAdmin(a.adminFile, name, password)
	if errors.Is(err, errAdminUsername) || errors.Is(err, errAdminPassword) {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	a.admin = admin
	a.failures = 0
	a.retryAfter = time.Time{}
	return true
}
