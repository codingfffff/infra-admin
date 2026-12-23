package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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

func newAdmin(username string, password []byte) (adminCredentials, error) {
	if !validUsername.MatchString(username) {
		return adminCredentials{}, errAdminUsername
	}
	hash, err := hashPassword(password)
	if err != nil {
		return adminCredentials{}, err
	}
	return adminCredentials{Username: username, Hash: hash}, nil
}

func saveAdmin(path, username string, password []byte) (adminCredentials, error) {
	admin, err := newAdmin(username, password)
	if err != nil {
		return adminCredentials{}, err
	}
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
	shared, err := connectCluster()
	if err != nil {
		return err
	}
	users := &userStore{db: shared}
	if shared != nil {
		defer shared.close()
	} else if users, err = openUsers(filepath.Join(filepath.Dir(adminPath()), "users.json")); err != nil {
		return err
	}
	if _, exists, err := users.find(strings.ToLower(username)); err != nil {
		return err
	} else if exists {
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
	if shared != nil {
		admin, err := newAdmin(username, password)
		if err == nil {
			err = shared.saveAdmin(admin)
		}
		if err == nil {
			err = shared.revokeUser("")
		}
		if err == nil {
			fmt.Printf("관리자 계정 %s을(를) 저장했습니다.\n", username)
		}
		return err
	}
	if _, err := saveAdmin(adminPath(), username, password); err != nil {
		return err
	}
	fmt.Printf("관리자 계정 %s을(를) 저장했습니다. 실행 중인 서버는 재시작하세요.\n", username)
	return nil
}

func (a *app) authenticate(w http.ResponseWriter, r *http.Request, fromCLI bool, onSuccess func(user string, epoch int64)) {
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
	name := strings.ToLower(strings.TrimSpace(input.Username))
	adminEpoch, err := a.sessionEpoch("")
	var userEpoch int64
	if err == nil {
		userEpoch, err = a.sessionEpoch(name)
	}
	var admin adminCredentials
	if err == nil {
		admin, err = a.currentAdmin()
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if admin.Username == "" {
		writeError(w, http.StatusConflict, "먼저 관리자 계정을 등록하세요")
		return
	}
	if strings.EqualFold(name, admin.Username) {
		if a.verifyPassword(w, name, admin.Hash, input.Password) {
			onSuccess("", adminEpoch)
		}
		return
	}
	user, _, err := a.users.find(name)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !a.verifyPassword(w, name, user.Hash, input.Password) {
		return
	}
	if user.Disabled {
		writeError(w, http.StatusForbidden, "사용이 중지된 계정입니다. 시스템 관리자에게 문의하세요")
		return
	}
	if user.MustChange && fromCLI {
		writeError(w, http.StatusForbidden, "웹에서 임시 비밀번호를 먼저 변경하세요")
		return
	}
	now := time.Now().UTC()
	if err := a.users.change(name, func(user *registeredUser) { user.LastLogin = &now }); err != nil {
		log.Printf("마지막 로그인 저장 실패: %v", err)
	}
	onSuccess(name, userEpoch)
}

// verifyPassword requires loginMu, which also serializes password changes and session creation.
func (a *app) verifyPassword(w http.ResponseWriter, account, hash, value string) bool {
	account = strings.ToLower(account)
	locked := time.Now().Before(a.retryAfter)
	if a.cluster != nil {
		var err error
		if locked, err = a.cluster.loginLocked(account); err != nil {
			writeStoreError(w, err)
			return false
		}
	}
	if locked {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "로그인이 여러 번 실패했습니다. 잠시 후 다시 시도하세요")
		return false
	}
	password := []byte(value)
	defer clear(password)
	matched := matchesPassword(hash, password)
	if a.cluster != nil {
		record := a.cluster.loginFailed
		if matched {
			record = a.cluster.loginSucceeded
		}
		if err := record(account); err != nil {
			writeStoreError(w, err)
			return false
		}
	} else if matched {
		a.failures = 0
	} else if a.failures++; a.failures >= 5 {
		a.retryAfter = time.Now().Add(10 * time.Second)
		a.failures = 0
	}
	if matched {
		return true
	}
	writeError(w, http.StatusUnauthorized, "아이디 또는 비밀번호를 확인하세요")
	return false
}

// currentAdmin requires loginMu.
func (a *app) currentAdmin() (adminCredentials, error) {
	if a.cluster != nil {
		return a.cluster.admin()
	}
	return a.admin, nil
}

func (a *app) canWebSetup(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback() && strings.HasPrefix(a.requestOrigin(r), "http://") &&
		r.Header.Get("Forwarded") == "" && r.Header.Get("X-Forwarded-For") == "" &&
		r.Header.Get("X-Forwarded-Host") == "" && r.Header.Get("X-Forwarded-Proto") == ""
}

func (a *app) setupStatus(w http.ResponseWriter, r *http.Request) {
	a.loginMu.Lock()
	admin, err := a.currentAdmin()
	a.loginMu.Unlock()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	required := admin.Username == ""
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
	if admin, err := a.currentAdmin(); err != nil {
		writeStoreError(w, err)
		return
	} else if admin.Username != "" {
		writeError(w, http.StatusConflict, "관리자 계정이 이미 등록되어 있습니다")
		return
	}
	epoch, err := a.sessionEpoch("")
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if a.replaceAdmin(w, strings.TrimSpace(input.Username), input.Password) {
		a.startWebSession(w, r, "", epoch)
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
		admin, err := a.currentAdmin()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if !a.verifyPassword(w, admin.Username, admin.Hash, input.CurrentPassword) ||
			!a.replaceAdmin(w, admin.Username, input.NewPassword) {
			return
		}
	} else {
		user, ok, err := a.users.find(name)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		if !ok || !a.verifyPassword(w, name, user.Hash, input.CurrentPassword) {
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
			err = a.users.updateHash(name, hash, false)
		}
		if err != nil {
			writeStoreError(w, err)
			return
		}
	}
	a.record(name, "비밀번호 변경", "본인 계정")
	err := a.revokeUserSessions(name)
	var epoch int64
	if err == nil {
		epoch, err = a.sessionEpoch(name)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.startWebSession(w, r, name, epoch)
}

func (a *app) replaceAdmin(w http.ResponseWriter, name, value string) bool {
	password := []byte(value)
	defer clear(password)
	var admin adminCredentials
	var err error
	if a.cluster == nil {
		admin, err = saveAdmin(a.adminFile, name, password)
	} else if admin, err = newAdmin(name, password); err == nil {
		err = a.cluster.saveAdmin(admin)
	}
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
