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
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
)

//go:embed web/*
var web embed.FS

const (
	roleAPI     = "api"     // accounts, inventory and history
	roleGateway = "gateway" // SSH terminals, forwarding and connection checks
)

const sessionCookie = "sshm_web_session"
const (
	sessionDuration    = 8 * time.Hour
	cliSessionDuration = 30 * 24 * time.Hour // A device can be disconnected from the web at any time.
)

type app struct {
	cluster         *cluster // nil when running alone on local files
	role            string
	activity        activityLog
	audit           auditLog
	projects        projectStore
	uses            useStore
	alerts          alertStore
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
	approvals       map[string]cliRequest // standalone only, guarded by mu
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
	device     string      // CLI only
	epoch      int64       // cluster only
	key        string      // cluster only
	account    userProfile // filled in for each request, never stored
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = run()
	case os.Args[1] == "set-admin":
		err = setAdmin(os.Args[2:])
	case os.Args[1] == "import" && len(os.Args) == 3:
		err = importFiles(os.Args[2])
	default:
		err = errors.New("사용법: webgate [set-admin [아이디] | import <데이터 폴더>]")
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
	role := os.Getenv("SSHM_WEB_ROLE")
	if role != "" && role != roleAPI && role != roleGateway {
		return errors.New("SSHM_WEB_ROLE에는 api 또는 gateway를 사용하세요")
	}
	shared, err := connectCluster()
	if err != nil {
		return err
	}
	if shared != nil {
		defer shared.close()
	} else if role != "" {
		return errors.New("SSHM_WEB_ROLE에는 SSHM_WEB_DATABASE_URL과 SSHM_WEB_REDIS_URL이 필요합니다")
	}
	app := &app{
		cluster: shared, role: role, adminFile: adminPath(), hostsToken: hostsToken, hostsWriteToken: hostsWriteToken, origin: origin,
		assets: envOr("SSHM_WEB_ASSETS", "node_modules"), sessions: make(map[string]loginSession),
		terminals: make(chan struct{}, 16),
	}
	if shared != nil {
		err = app.openShared(role != roleGateway)
	} else {
		err = app.openFiles(filepath.Dir(inventoryPath()))
	}
	if err != nil {
		return err
	}
	standalone := shared == nil && bindIP.IsLoopback() && origin == localOrigin
	aliasOrigin, localListener, err := setupLocalDomain(port, standalone, runtime.GOOS)
	if err != nil {
		return err
	}
	app.localOrigin = aliasOrigin
	if localListener != nil {
		defer localListener.Close()
	}
	if standalone && os.Getenv("SSHM_WEB_LOCAL_CLI") != "0" {
		app.localCLI, err = managed.ProvisionLocalCLI(localOrigin)
		if err != nil {
			return fmt.Errorf("로컬 CLI 인증 설정: %w", err)
		}
	}
	interval, err := time.ParseDuration(envOr("SSHM_WEB_CHECK_INTERVAL", "5m"))
	if err != nil || interval < 0 || interval > 0 && interval < time.Minute {
		return errors.New("SSHM_WEB_CHECK_INTERVAL은 0 또는 1m 이상이어야 합니다")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if interval > 0 && role != roleAPI {
		go every(ctx, interval, "자동 연결 확인", func() error { return app.checkAll(ctx, interval) })
	}
	if shared != nil && role != roleAPI {
		go every(ctx, 2*time.Second, "세션 점검", app.sweepShells)
	}
	if shared == nil { // sweepShells does this in a cluster.
		go every(ctx, 10*time.Second, "접속 권한 점검", func() error { app.closeUnavailable("", false); return nil })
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
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop()
	shutdown, cancel := storageContext()
	defer cancel()
	err = server.Shutdown(shutdown)
	app.activity.closeAll()
	return err
}

func every(ctx context.Context, interval time.Duration, name string, run func() error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := run(); err != nil {
				log.Printf("%s 실패: %v", name, err)
			}
		}
	}
}

// checkAll starts a scheduled check. In a cluster only the first gateway to reach each interval runs it.
func (a *app) checkAll(ctx context.Context, interval time.Duration) error {
	if a.cluster != nil {
		limit, cancel := storageContext()
		defer cancel()
		first, err := a.cluster.redis.SetNX(limit, "infra:checks:scheduled", 1, interval-time.Second).Result()
		if err != nil || !first {
			return err
		}
	}
	vms, err := a.store.List()
	if err != nil {
		return err
	}
	started, err := a.checks.begin(vms)
	if !started || err != nil {
		return err
	}
	return a.reviewIncidents(ctx, vms, a.checkVMs(loginSession{ctx: ctx}, vms))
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
	loopback := parsed.Scheme == "http" && net.ParseIP(parsed.Hostname()).IsLoopback() // e.g. a published container port
	if parsed.Scheme != "https" && origin != localOrigin && !localDomain && !loopback {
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

func (a *app) assetRoutes(mux *http.ServeMux) {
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
}

func (a *app) apiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/signup", a.signup)
	mux.HandleFunc("GET /api/setup", a.setupStatus)
	mux.HandleFunc("POST /api/setup", a.setupAdmin)
	mux.HandleFunc("PUT /api/account/password", a.requireUser(a.changePassword))
	mux.HandleFunc("GET /api/admin/users", a.requireWebAdmin(a.listUsers))
	mux.HandleFunc("PUT /api/admin/users/{username}/vms", a.requireWebAdmin(a.updateUserGrants))
	mux.HandleFunc("PUT /api/admin/users/{username}/account", a.requireWebAdmin(a.updateAccount))
	mux.HandleFunc("POST /api/admin/users/{username}/password", a.requireWebAdmin(a.resetPassword))
	mux.HandleFunc("GET /api/projects", a.requireBrowser(a.listProjects))
	mux.HandleFunc("POST /api/projects", a.requireWebAdmin(a.createProject))
	mux.HandleFunc("PUT /api/projects/{name}", a.requireBrowser(a.updateProject))
	mux.HandleFunc("DELETE /api/projects/{name}", a.requireWebAdmin(a.deleteProject))
	mux.HandleFunc("GET /api/projects/{name}/members", a.requireBrowser(a.listMembers))
	mux.HandleFunc("PUT /api/projects/{name}/members/{username}", a.requireBrowser(a.saveMember))
	mux.HandleFunc("DELETE /api/projects/{name}/members/{username}", a.requireBrowser(a.removeMember))
	mux.HandleFunc("GET /api/requests", a.requireBrowser(a.listRequests))
	mux.HandleFunc("POST /api/requests", a.requireBrowser(a.createRequest))
	mux.HandleFunc("POST /api/requests/{id}", a.requireBrowser(a.answerRequest))
	mux.HandleFunc("DELETE /api/requests/{id}", a.requireBrowser(a.cancelRequest))
	mux.HandleFunc("GET /api/shortcuts", a.requireBrowser(a.listShortcuts))
	mux.HandleFunc("POST /api/shortcuts", a.requireBrowser(a.saveShortcut))
	mux.HandleFunc("PUT /api/shortcuts/{id}", a.requireBrowser(a.saveShortcut))
	mux.HandleFunc("DELETE /api/shortcuts/{id}", a.requireBrowser(a.deleteShortcut))
	mux.HandleFunc("GET /api/account/servers", a.requireBrowser(a.listUses))
	mux.HandleFunc("PUT /api/vms/{id}/favorite", a.requireBrowser(a.saveFavorite))
	mux.HandleFunc("DELETE /api/vms/{id}/favorite", a.requireBrowser(a.saveFavorite))
	mux.HandleFunc("POST /api/cli/login", a.cliLogin)
	mux.HandleFunc("POST /api/cli/authorize", a.requestCLIApproval)
	mux.HandleFunc("POST /api/cli/token", a.finishCLIApproval)
	mux.HandleFunc("POST /api/cli/logout", a.cliLogout)
	mux.HandleFunc("GET /api/account/cli-requests/{code}", a.requireBrowser(a.showCLIApproval))
	mux.HandleFunc("POST /api/account/cli-requests/{code}", a.requireBrowser(a.answerCLIApproval))
	mux.HandleFunc("GET /api/account/devices", a.requireBrowser(a.listCLIDevices))
	mux.HandleFunc("DELETE /api/account/devices/{id}", a.requireBrowser(a.removeCLIDevice))
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/session", a.requireUser(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Authenticated bool   `json:"authenticated"`
			Role          string `json:"role"`
			User          string `json:"user"`
			MustChange    bool   `json:"mustChange"`
		}{true, sessionRole(requestPrincipal(r).account), requestPrincipal(r).user, requestPrincipal(r).account.MustChange})
	}))
	mux.HandleFunc("GET /api/vms", a.requireUser(func(w http.ResponseWriter, r *http.Request) {
		vms, err := a.visibleVMs(requestPrincipal(r))
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, vms)
	}))
	mux.HandleFunc("POST /api/vms", a.requireBrowser(a.saveVM))
	mux.HandleFunc("PUT /api/vms", a.requireBrowser(a.editVMs))
	mux.HandleFunc("GET /api/incidents", a.requireBrowser(a.listIncidents))
	mux.HandleFunc("GET /api/alerts", a.requireWebAdmin(a.listAlertChannels))
	mux.HandleFunc("POST /api/alerts", a.requireWebAdmin(a.saveAlertChannel))
	mux.HandleFunc("PUT /api/alerts/{id}", a.requireWebAdmin(a.saveAlertChannel))
	mux.HandleFunc("DELETE /api/alerts/{id}", a.requireWebAdmin(a.deleteAlertChannel))
	mux.HandleFunc("POST /api/alerts/{id}/test", a.requireWebAdmin(a.testAlertChannel))
	mux.HandleFunc("GET /api/groups", a.requireWebAdmin(func(w http.ResponseWriter, r *http.Request) {
		groups, err := a.store.Groups()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, groups)
	}))
	mux.HandleFunc("POST /api/groups", a.requireWebAdmin(a.saveGroup))
	mux.HandleFunc("PUT /api/groups", a.requireWebAdmin(a.saveGroup))
	mux.HandleFunc("DELETE /api/groups", a.requireWebAdmin(a.deleteGroup))
	mux.HandleFunc("PUT /api/vms/{id}", a.requireBrowser(a.saveVM))
	mux.HandleFunc("DELETE /api/vms/{id}", a.requireBrowser(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !a.managesVM(w, r, id) {
			return
		}
		alias := a.vmAlias(id)
		if err := a.store.Delete(id); err != nil {
			writeStoreError(w, err)
			return
		}
		a.closeUnavailable(id, true)
		a.checks.invalidate(id)
		if err := a.uses.forgetVM(id); err != nil {
			log.Printf("즐겨찾기 정리 실패: %v", err)
		}
		a.record(requestPrincipal(r).user, "VM 삭제", alias)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/activity", a.requireWebAdmin(a.listActivity))
	mux.HandleFunc("GET /api/audit", a.requireWebAdmin(a.listAudit))
	mux.HandleFunc("DELETE /api/activity/{id}", a.requireWebAdmin(a.endActivity))
	mux.HandleFunc("PUT /api/vms/{id}/personal", a.requireUser(a.savePersonal))
	mux.HandleFunc("DELETE /api/vms/{id}/personal", a.requireUser(a.savePersonal))
	mux.HandleFunc("GET /api/hosts", a.hosts)
	mux.HandleFunc("GET /api/hosts/import", a.requireWebAdmin(a.hostCandidates))
	mux.HandleFunc("GET /api/hosts/document", a.hostsDocument)
	mux.HandleFunc("PUT /api/hosts/document", a.updateHostsDocument)
	mux.HandleFunc("DELETE /api/vms/{id}/host-key", a.requireBrowser(a.resetHostKey))
	mux.HandleFunc("DELETE /api/admin/users/{username}", a.requireWebAdmin(a.deleteUser))
}

// gatewayRoutes open SSH connections to VMs.
func (a *app) gatewayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vms/check", a.requireUser(a.checkReport))
	mux.HandleFunc("POST /api/vms/check", a.requireUser(a.startChecks))
	mux.HandleFunc("POST /api/cli/vms/check", a.requireCLI(a.startChecks))
	mux.HandleFunc("GET /api/vms/{id}/terminal", a.terminal(false))
	mux.HandleFunc("GET /api/cli/vms/{id}/terminal", a.terminal(true))
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	if a.role == "" {
		a.assetRoutes(mux)
	}
	if a.role != roleGateway {
		a.apiRoutes(mux)
	}
	if a.role != roleAPI {
		a.gatewayRoutes(mux)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			a.health(w, r)
			return
		}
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
	if a.cluster != nil {
		session, ok := a.cluster.findSession(value)
		return session, ok && session.cli == cli
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[value]
	return session, ok && session.cli == cli && session.valid()
}

func (s loginSession) valid() bool {
	return s.ctx.Err() == nil && (s.expires.IsZero() || time.Now().Before(s.expires))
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
	a.authenticate(w, r, false, func(user string, epoch int64) {
		if old, _, ok := a.session(r); ok {
			if err := a.revoke(old); err != nil {
				writeStoreError(w, err)
				return
			}
		}
		a.startWebSession(w, r, user, epoch)
	})
}

func (a *app) startWebSession(w http.ResponseWriter, r *http.Request, user string, epoch int64) {
	token, ok := a.issueSession(w, false, user, "", epoch)
	if !ok {
		return
	}
	http.SetCookie(w, a.cookie(r, token, int(sessionDuration.Seconds())))
	w.WriteHeader(http.StatusNoContent)
}

// cliLogin signs in with a password, for a CLI on a machine without a browser.
func (a *app) cliLogin(w http.ResponseWriter, r *http.Request) {
	if fromBrowser(r) {
		writeError(w, http.StatusForbidden, "CLI에서 로그인하세요")
		return
	}
	a.authenticate(w, r, true, func(user string, epoch int64) {
		if token, ok := a.newSession(w, true, user, bearer(r), epoch, "비밀번호로 로그인한 CLI"); ok {
			writeJSON(w, http.StatusOK, map[string]string{"token": token, "role": a.cliRole(user)})
		}
	})
}

func (a *app) issueSession(w http.ResponseWriter, cli bool, user, previous string, epoch int64) (string, bool) {
	return a.newSession(w, cli, user, previous, epoch, "")
}

func (a *app) newSession(w http.ResponseWriter, cli bool, user, previous string, epoch int64, device string) (string, bool) {
	token, err := infra.RandomToken(32)
	if err != nil {
		writeStoreError(w, err)
		return "", false
	}
	if a.cluster != nil {
		return token, a.cluster.saveSession(w, token, cli, user, previous, epoch, device)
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
	session := loginSession{cli: cli, user: user, device: device}
	if cli {
		session.expires = time.Now().Add(cliSessionDuration)
		session.ctx, session.cancel = context.WithCancel(context.Background())
	} else {
		session.ctx, session.cancel = context.WithTimeout(context.Background(), sessionDuration)
	}
	a.sessions[token] = session
	return token, true
}

func (a *app) revoke(token string) error {
	if a.cluster != nil {
		return a.cluster.revokeToken(token)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if session, ok := a.sessions[token]; ok {
		session.cancel()
		delete(a.sessions, token)
	}
	return nil
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "허용된 주소에서 요청하세요")
		return
	}
	if token, _, ok := a.session(r); ok {
		if err := a.revoke(token); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	http.SetCookie(w, a.cookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) hosts(w http.ResponseWriter, r *http.Request) {
	if a.allowHosts(w, r, false) {
		entries, err := a.hostDocuments.Entries()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, entries)
	}
}

// managesVM requires a role over the VM's current project.
func (a *app) managesVM(w http.ResponseWriter, r *http.Request, id string) bool {
	vms, err := a.store.List()
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	account := requestPrincipal(r).account
	index := slices.IndexFunc(vms, hasID(id))
	if index < 0 && account.Admin {
		writeStoreError(w, infra.ErrNotFound)
		return false
	}
	if index < 0 || !account.manages(workspaceName(vms[index])) {
		writeError(w, http.StatusForbidden, "이 작업을 수행할 권한이 없습니다")
		return false
	}
	return true
}

func (a *app) saveVM(w http.ResponseWriter, r *http.Request) {
	var input struct {
		infra.VM
		SSHPassword   string `json:"sshPassword"`
		SSHKey        string `json:"sshKey"`
		SSHPassphrase string `json:"sshPassphrase"`
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	input.Workspace = strings.TrimSpace(input.Workspace)
	if input.Workspace == defaultProject {
		input.Workspace = ""
	}
	if !requestPrincipal(r).account.manages(workspaceName(input.VM)) {
		writeError(w, http.StatusForbidden, "관리하는 프로젝트에만 서버를 등록할 수 있습니다")
		return
	}
	if r.Method == http.MethodPut && !a.managesVM(w, r, r.PathValue("id")) {
		return
	}
	if !a.mayUseJump(w, r, input.VM) {
		return
	}
	password, err := sshSecret(input.Auth, input.SSHPassword, input.SSHKey, input.SSHPassphrase)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer clear(password)
	vm, err := a.store.Put(r.PathValue("id"), input.VM, password)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.closeUnavailable(vm.ID, false)
	a.checks.invalidate(vm.ID)
	status, action := http.StatusOK, "VM 수정"
	if r.Method == http.MethodPost {
		status, action = http.StatusCreated, "VM 등록"
	}
	a.record(requestPrincipal(r).user, action, vm.Alias)
	writeJSON(w, status, vm)
}

// mayUseJump keeps a project manager from sending connections through a jump host of someone else's project.
// Saving other fields of a VM that a system administrator put behind one stays possible.
func (a *app) mayUseJump(w http.ResponseWriter, r *http.Request, next infra.VM) bool {
	account := requestPrincipal(r).account
	if next.Jump == "" || account.Admin {
		return true
	}
	vms, err := a.store.List()
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	if index := slices.IndexFunc(vms, hasID(r.PathValue("id"))); index >= 0 {
		if old := vms[index]; old.Jump == next.Jump && strings.EqualFold(old.Address, strings.TrimSpace(next.Address)) && old.Port == next.Port {
			return true
		}
	}
	if index := slices.IndexFunc(vms, hasID(next.Jump)); index < 0 || !account.manages(workspaceName(vms[index])) {
		writeError(w, http.StatusForbidden, "관리하는 프로젝트의 서버만 점프 호스트로 지정할 수 있습니다")
		return false
	}
	return true
}

// sshSecret returns the password or prepared key to store, or nothing when the saved one stays.
func sshSecret(auth, password, key, passphrase string) ([]byte, error) {
	if auth != infra.AuthKey {
		return []byte(password), nil
	}
	if key == "" {
		return nil, nil
	}
	return infra.PrepareKey([]byte(key), []byte(passphrase))
}

// resetHostKey accepts a reinstalled VM's new SSH server key on its next connection.
func (a *app) resetHostKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !a.managesVM(w, r, id) {
		return
	}
	if err := a.store.ResetHostKey(id); err != nil {
		writeStoreError(w, err)
		return
	}
	a.checks.invalidate(id)
	a.record(requestPrincipal(r).user, "SSH 서버 키 초기화", a.vmAlias(id))
	w.WriteHeader(http.StatusNoContent)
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
	status, action, target := http.StatusOK, "그룹 이름 변경", input.Previous+" → "+name
	if r.Method == http.MethodPost {
		status, action, target = http.StatusCreated, "그룹 생성", name
	}
	a.record(requestPrincipal(r).user, action, target)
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
	a.record(requestPrincipal(r).user, "그룹 삭제", input.Name)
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
	case errors.Is(err, infra.ErrNotFound), errors.Is(err, infra.ErrGroupNotFound), errors.Is(err, errUserNotFound),
		errors.Is(err, errProjectNotFound), errors.Is(err, errRequestNotFound),
		errors.Is(err, errShortcutNotFound), errors.Is(err, errAlertNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, infra.ErrConflict), errors.Is(err, infra.ErrGroupConflict), errors.Is(err, errProjectConflict),
		errors.Is(err, errRequestConflict), errors.Is(err, infra.ErrJumpInUse):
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
