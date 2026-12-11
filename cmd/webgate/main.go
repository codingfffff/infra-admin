package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
)

//go:embed web/*
var web embed.FS

const sessionCookie = "sshm_web_session"
const sessionDuration = 8 * time.Hour

type app struct {
	activity        activityLog
	personal        *infra.Inventory
	personalMu      sync.Mutex
	store           *infra.Inventory
	checks          connectionChecks
	admin           adminCredentials
	adminFile       string
	users           *userStore
	hostsToken      string
	hostsWriteToken string
	hostDocuments   *infra.HostsDocuments
	localCLI        managed.Client
	origin          string
	localOrigin     string
	assets          string
	terminals       chan struct{}
	mu              sync.Mutex
	sessions        map[string]loginSession
	loginMu         sync.Mutex
	failures        int
	retryAfter      time.Time
}

type loginSession struct {
	expires    time.Time
	openShells int
	ctx        context.Context
	cancel     context.CancelFunc
	cli        bool
	user       string
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = run()
	case os.Args[1] == "set-admin":
		err = setAdmin(os.Args[2:])
	default:
		err = errors.New("사용법: webgate [set-admin [아이디]]")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func run() error {
	hostsToken := os.Getenv("SSHM_WEB_HOSTS_TOKEN")
	hostsWriteToken := os.Getenv("SSHM_WEB_HOSTS_WRITE_TOKEN")
	if path := os.Getenv("SSHM_WEB_HOSTS_WRITE_TOKEN_FILE"); path != "" {
		value, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hostsWriteToken = strings.TrimSpace(string(value))
	}
	if (hostsToken != "" && !validToken(hostsToken)) || (hostsWriteToken != "" && (!validToken(hostsWriteToken) || hostsWriteToken == hostsToken)) {
		return errors.New("동기화 토큰은 32~256자의 공백 없는 ASCII 문자열이어야 합니다")
	}
	port := envOr("SSHM_WEB_PORT", "8788")
	if value, err := strconv.Atoi(port); err != nil || value < 1 || value > 65535 {
		return errors.New("SSHM_WEB_PORT에 유효한 TCP 포트를 입력하세요")
	}
	bindIP := net.ParseIP(envOr("SSHM_WEB_BIND_ADDRESS", "127.0.0.1"))
	if bindIP == nil {
		return errors.New("SSHM_WEB_BIND_ADDRESS에 유효한 IP 주소를 입력하세요")
	}
	address := net.JoinHostPort(bindIP.String(), port)
	localOrigin := "http://" + net.JoinHostPort("127.0.0.1", port)
	origin, err := parsePublicOrigin(envOr("SSHM_WEB_PUBLIC_URL", localOrigin), localOrigin)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	store, err := infra.OpenInventory(inventoryPath(),
		envOr("SSHM_WEB_KEY_FILE", filepath.Join(filepath.Dir(inventoryPath()), "ssh.key")))
	if err != nil {
		return err
	}
	hostDocuments, err := infra.OpenHostsDocuments(filepath.Join(filepath.Dir(inventoryPath()), "hosts.json"), store)
	if err != nil {
		return err
	}
	aliasOrigin, localListener, err := setupLocalDomain(port, bindIP.IsLoopback() && origin == localOrigin, runtime.GOOS)
	if err != nil {
		return err
	}
	if localListener != nil {
		defer localListener.Close()
	}
	adminFile := adminPath()
	admin, err := openAdmin(adminFile)
	if err != nil {
		return err
	}
	users, err := openUsers(filepath.Join(filepath.Dir(adminFile), "users.json"))
	if err != nil {
		return fmt.Errorf("사용자 계정 읽기: %w", err)
	}
	var localCLI managed.Client
	if bindIP.IsLoopback() && origin == localOrigin && os.Getenv("SSHM_WEB_LOCAL_CLI") != "0" {
		localCLI, err = managed.ProvisionLocalCLI(localOrigin)
		if err != nil {
			return fmt.Errorf("로컬 CLI 인증 설정: %w", err)
		}
	}
	app := &app{
		store: store, admin: admin, adminFile: adminFile, users: users, hostsToken: hostsToken, hostsWriteToken: hostsWriteToken, hostDocuments: hostDocuments,
		localCLI: localCLI,
		origin:   origin, localOrigin: aliasOrigin,
		assets: envOr("SSHM_WEB_ASSETS", "node_modules"), sessions: make(map[string]loginSession),
		terminals: make(chan struct{}, 16),
	}
	app.personal, err = infra.OpenInventory(filepath.Join(filepath.Dir(inventoryPath()), "personal.json"), envOr("SSHM_WEB_KEY_FILE", filepath.Join(filepath.Dir(inventoryPath()), "ssh.key")))
	if err != nil {
		return err
	}
	if err := app.activity.load(filepath.Join(filepath.Dir(inventoryPath()), "connections.json")); err != nil {
		return err
	}
	interval, err := time.ParseDuration(envOr("SSHM_WEB_CHECK_INTERVAL", "5m"))
	if err != nil || interval < 0 || interval > 0 && interval < time.Minute {
		return errors.New("SSHM_WEB_CHECK_INTERVAL은 0 또는 1m 이상이어야 합니다")
	}
	if interval > 0 {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					app.scheduleChecks(loginSession{ctx: ctx}, store.List())
				}
			}
		}()
	}
	log.Printf("Infra Console %s (수신 %s)", app.origin, address)
	server := &http.Server{Handler: app.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	if aliasOrigin != "" {
		log.Printf("로컬 도메인 %s", aliasOrigin)
	}
	if localListener != nil {
		go func() {
			if err := server.Serve(localListener); !errors.Is(err, http.ErrServerClosed) {
				log.Printf("로컬 도메인 HTTP 서버: %v", err)
			}
		}()
	}
	return server.Serve(listener)
}

func parsePublicOrigin(value, localOrigin string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", errors.New("SSHM_WEB_PUBLIC_URL에 경로 없는 서버 주소를 입력하세요")
	}
	localDomain := parsed.Scheme == "http" && strings.EqualFold(parsed.Hostname(), infra.LocalDomain)
	if localDomain {
		parsed.Host = strings.ToLower(parsed.Host)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	if parsed.Scheme != "https" && origin != localOrigin && !localDomain {
		return "", errors.New("SSHM_WEB_PUBLIC_URL의 외부 주소에는 HTTPS를 사용하세요")
	}
	return origin, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func validToken(token string) bool {
	return len(token) >= 32 && len(token) <= 256 && strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", static("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", static("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /style.css", static("style.css", "text/css; charset=utf-8"))
	for path, asset := range map[string]string{
		"xterm.js": "@xterm/xterm/lib/xterm.js", "xterm.css": "@xterm/xterm/css/xterm.css",
		"addon-fit.js": "@xterm/addon-fit/lib/addon-fit.js",
	} {
		mux.HandleFunc("GET /assets/"+path, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, filepath.Join(a.assets, filepath.FromSlash(asset)))
		})
	}
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/signup", a.signup)
	mux.HandleFunc("GET /api/setup", a.setupStatus)
	mux.HandleFunc("POST /api/setup", a.setupAdmin)
	mux.HandleFunc("PUT /api/account/password", a.requireUser(a.changePassword))
	mux.HandleFunc("GET /api/admin/users", a.requireWebAdmin(a.listUsers))
	mux.HandleFunc("PUT /api/admin/users/{username}/vms", a.requireWebAdmin(a.updateUserGrants))
	mux.HandleFunc("POST /api/cli/login", a.cliLogin)
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/session", a.requireUser(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Authenticated bool   `json:"authenticated"`
			Role          string `json:"role"`
		}{true, sessionRole(requestPrincipal(r).user)})
	}))
	mux.HandleFunc("GET /api/vms", a.requireUser(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, a.visibleVMs(requestPrincipal(r)))
	}))
	mux.HandleFunc("POST /api/vms", a.requireAdmin(a.saveVM))
	mux.HandleFunc("GET /api/groups", a.requireWebAdmin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, a.store.Groups())
	}))
	mux.HandleFunc("POST /api/groups", a.requireWebAdmin(a.saveGroup))
	mux.HandleFunc("PUT /api/groups", a.requireWebAdmin(a.saveGroup))
	mux.HandleFunc("DELETE /api/groups", a.requireWebAdmin(a.deleteGroup))
	mux.HandleFunc("GET /api/vms/check", a.requireUser(a.checkReport))
	mux.HandleFunc("POST /api/vms/check", a.requireUser(a.startChecks))
	mux.HandleFunc("POST /api/cli/vms/check", a.requireCLI(a.startChecks))
	mux.HandleFunc("PUT /api/vms/{id}", a.requireAdmin(a.saveVM))
	mux.HandleFunc("DELETE /api/vms/{id}", a.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := a.store.Delete(id); err != nil {
			writeStoreError(w, err)
			return
		}
		a.closeUnavailable(id, true)
		a.checks.invalidate(id)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/activity", a.requireWebAdmin(a.listActivity))
	mux.HandleFunc("DELETE /api/activity/{id}", a.requireWebAdmin(a.endActivity))
	mux.HandleFunc("PUT /api/vms/{id}/personal", a.requireUser(a.savePersonal))
	mux.HandleFunc("DELETE /api/vms/{id}/personal", a.requireUser(a.savePersonal))
	mux.HandleFunc("GET /api/hosts", a.hosts)
	mux.HandleFunc("GET /api/hosts/import", a.requireWebAdmin(a.hostCandidates))
	mux.HandleFunc("GET /api/hosts/document", a.hostsDocument)
	mux.HandleFunc("PUT /api/hosts/document", a.updateHostsDocument)
	mux.HandleFunc("GET /api/vms/{id}/terminal", a.terminal(false))
	mux.HandleFunc("GET /api/cli/vms/{id}/terminal", a.terminal(true))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := a.requestOrigin(r)
		if origin == "" {
			writeError(w, http.StatusBadRequest, "등록된 주소에서 접속하세요")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' "+
			strings.Replace(origin, "http", "ws", 1)+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		mux.ServeHTTP(w, r)
	})
}

func (a *app) requestOrigin(r *http.Request) string {
	if _, localHost, ok := strings.Cut(a.localOrigin, "://"); ok && strings.EqualFold(r.Host, localHost) {
		return a.localOrigin
	}
	_, primaryHost, _ := strings.Cut(a.origin, "://")
	if strings.EqualFold(r.Host, primaryHost) {
		return a.origin
	}
	return ""
}

func static(file, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := web.ReadFile("web/" + file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}
}

func matchesToken(received, expected string) bool {
	got, want := sha256.Sum256([]byte(received)), sha256.Sum256([]byte(expected))
	return expected != "" && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func bearer(r *http.Request) string {
	value, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return value
}

func (a *app) session(r *http.Request) (string, loginSession, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", loginSession{}, false
	}
	session, ok := a.findSession(cookie.Value, false)
	return cookie.Value, session, ok
}

func (a *app) findSession(value string, cli bool) (loginSession, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[value]
	return session, ok && session.cli == cli && session.valid()
}

func (s loginSession) valid() bool {
	return s.ctx.Err() == nil && (s.expires.IsZero() || time.Now().Before(s.expires))
}

func (a *app) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return a.access(next, true, false)
}

func (a *app) cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true,
		Secure: strings.HasPrefix(a.requestOrigin(r), "https://"), SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "등록된 웹 주소로 접속하세요")
		return
	}
	a.authenticate(w, r, func(user string) {
		if old, _, ok := a.session(r); ok {
			a.revoke(old)
		}
		a.startWebSession(w, r, user)
	})
}

func (a *app) startWebSession(w http.ResponseWriter, r *http.Request, user string) {
	token, ok := a.startSession(w, false, user)
	if !ok {
		return
	}
	http.SetCookie(w, a.cookie(r, token, int(sessionDuration.Seconds())))
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) cliLogin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		writeError(w, http.StatusForbidden, "CLI에서 로그인하세요")
		return
	}
	a.authenticate(w, r, func(user string) {
		if token, ok := a.issueSession(w, true, user, bearer(r)); ok {
			writeJSON(w, http.StatusOK, map[string]string{"token": token, "role": sessionRole(user)})
		}
	})
}

func (a *app) startSession(w http.ResponseWriter, cli bool, user string) (string, bool) {
	return a.issueSession(w, cli, user, "")
}

func (a *app) issueSession(w http.ResponseWriter, cli bool, user, previous string) (string, bool) {
	token, err := infra.RandomToken(32)
	if err != nil {
		writeStoreError(w, err)
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	count := 0
	active := 0
	for key, session := range a.sessions {
		if !session.valid() && session.openShells == 0 {
			session.cancel()
			delete(a.sessions, key)
		} else if session.valid() && !(key == previous && session.cli) {
			active++
			if session.user == user {
				count++
			}
		}
	}
	if count >= 16 || (user != "" && active >= 512) {
		writeError(w, http.StatusTooManyRequests, "활성 로그인 세션이 너무 많습니다")
		return "", false
	}
	if old, ok := a.sessions[previous]; ok && old.cli {
		if old.user == user && old.openShells > 0 {
			old.expires = time.Now()
			a.sessions[previous] = old
		} else {
			old.cancel()
			delete(a.sessions, previous)
		}
	}
	session := loginSession{cli: cli, user: user}
	if cli {
		session.expires = time.Now().Add(sessionDuration)
		session.ctx, session.cancel = context.WithCancel(context.Background())
	} else {
		session.ctx, session.cancel = context.WithTimeout(context.Background(), sessionDuration)
	}
	a.sessions[token] = session
	return token, true
}

func (a *app) revoke(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if session, ok := a.sessions[token]; ok {
		session.cancel()
		delete(a.sessions, token)
	}
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "허용된 주소에서 요청하세요")
		return
	}
	if token, _, ok := a.session(r); ok {
		a.revoke(token)
	}
	http.SetCookie(w, a.cookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) hosts(w http.ResponseWriter, r *http.Request) {
	if a.allowHosts(w, r, false) {
		writeJSON(w, http.StatusOK, a.hostDocuments.Entries())
	}
}

func (a *app) saveVM(w http.ResponseWriter, r *http.Request) {
	var input struct {
		infra.VM
		SSHPassword string `json:"sshPassword"`
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	password := []byte(input.SSHPassword)
	defer clear(password)
	vm, err := a.store.Put(r.PathValue("id"), input.VM, password)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.closeUnavailable(vm.ID, false)
	a.checks.invalidate(vm.ID)
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	writeJSON(w, status, vm)
}

func (a *app) saveGroup(w http.ResponseWriter, r *http.Request) {
	var input struct{ Name, Previous string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if (r.Method == http.MethodPut) != (input.Previous != "") {
		writeError(w, http.StatusBadRequest, "편집할 그룹을 확인하세요")
		return
	}
	name, err := a.store.PutGroup(input.Previous, input.Name)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]string{"name": name})
}

func (a *app) deleteGroup(w http.ResponseWriter, r *http.Request) {
	var input struct{ Name string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.store.DeleteGroup(input.Name); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func readJSON(w http.ResponseWriter, r *http.Request, out any) error {
	return readSizedJSON(w, r, out, 32<<10)
}

func readSizedJSON(w http.ResponseWriter, r *http.Request, out any, limit int64) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return errors.New("요청 데이터를 확인하세요")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("요청 본문에는 JSON 하나만 사용할 수 있습니다")
	}
	return nil
}

func writeStoreError(w http.ResponseWriter, err error) {
	var validation *infra.ValidationError
	switch {
	case errors.As(err, &validation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, infra.ErrNotFound), errors.Is(err, infra.ErrGroupNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, infra.ErrConflict), errors.Is(err, infra.ErrGroupConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		log.Print(err)
		writeError(w, http.StatusInternalServerError, "서버에서 요청을 처리하지 못했습니다")
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
