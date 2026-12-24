package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

func (a *app) terminal(cli bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.openTerminal(w, r, cli)
	}
}

func (a *app) openTerminal(w http.ResponseWriter, r *http.Request, cli bool) {
	originOK := func(r *http.Request) bool {
		if cli {
			return r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == ""
		}
		return r.Header.Get("Origin") == a.requestOrigin(r)
	}
	if !originOK(r) {
		writeError(w, http.StatusForbidden, "허용된 주소에서 요청하세요")
		return
	}
	_, session, ok := a.session(r)
	if cli {
		session, ok = a.cliSession(r)
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "관리자 로그인이 필요합니다")
		return
	}
	target, err := a.sshTarget(session, r.PathValue("id"), r.URL.Query().Get("network"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer clear(target.password)
	vm := target.vm
	select {
	case a.terminals <- struct{}{}:
		defer func() { <-a.terminals }()
	default:
		writeError(w, http.StatusTooManyRequests, "열려 있는 터미널이 너무 많습니다")
		return
	}
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      originOK,
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(64 << 10)
	ctx, cancel := a.terminalContext(session, bearer(r), cli && r.URL.Query().Get("forward") == "")
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stop()
	output := &terminalOutput{ws: ws}
	channel := "웹"
	if cli {
		channel = "CLI"
	}
	forwardPort := r.URL.Query().Get("forward")
	if cli && forwardPort != "" {
		channel = "CLI 포워딩"
	}
	id, e := a.activity.start(vm.ID, vm.Alias, session.user, channel, cancel)
	if e != nil {
		return
	}
	status := "종료"
	defer func() { a.activity.update(id, status, true) }()
	if a.cluster != nil {
		defer a.cluster.watch(id, liveShell{session: session, vmID: vm.ID, cancel: cancel})()
	}
	if !a.mayConnect(session, vm.ID) {
		status = "권한 회수"
		return
	}
	client, conn, err := a.connectVM(ctx, vm, target.password, target.verify)
	if err == nil {
		defer client.Close()
		stopSSH := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stopSSH()
		a.activity.update(id, "접속 중", false)
		if err := a.uses.markConnected(session.user, vm.ID); err != nil {
			log.Printf("최근 접속 저장 실패: %v", err)
		}
		if cli && forwardPort == "" {
			go keepShellAlive(ctx, client, ws)
		}
		if cli && forwardPort != "" {
			err = forwardSSH(client, conn, ws, forwardPort)
		} else {
			err = runShell(client, conn, ws, output)
		}
	}
	if err != nil && ctx.Err() == nil {
		status = "연결 실패"
		log.Printf("SSH 연결 실패: %s (%T)", vm.Alias, err)
		output.status("error", sshFailure(err))
	}
}

func sshFailure(err error) string {
	var jump *jumpError
	switch {
	case errors.As(err, &jump):
		return "점프 호스트 " + jump.Error()
	case errors.Is(err, infra.ErrHostKeyChanged):
		return infra.ErrHostKeyChanged.Error()
	}
	return "SSH 연결에 실패했습니다. 주소와 SSH 계정, 비밀번호 또는 키를 확인하세요."
}

// statusError is a failure to report as it is, with its own HTTP status.
type statusError struct {
	status  int
	message string
}

func (e *statusError) Error() string { return e.message }

type sshTarget struct {
	vm       infra.VM
	password []byte
	verify   ssh.HostKeyCallback
}

// sshTarget finds how a session reaches a VM: with its own login when it saved one, and over the chosen network.
func (a *app) sshTarget(session loginSession, id, network string) (sshTarget, error) {
	if !a.mayConnect(session, id) {
		return sshTarget{}, &statusError{http.StatusForbidden, "이 서버에 접속할 권한이 없습니다"}
	}
	vm, password, err := a.store.SSHCredentials(id)
	if err != nil {
		return sshTarget{}, err
	}
	target := sshTarget{vm: vm, password: password, verify: a.hostKeyCallback(vm)}
	key, err := a.personalID(session.user, vm.ID)
	if err != nil {
		return sshTarget{}, err
	}
	if key != "" {
		clear(password)
		private, own, err := a.personal.SSHCredentials(key)
		if err != nil {
			return sshTarget{}, err
		}
		if private.Address != vm.Address || private.Port != vm.Port || private.Jump != vm.Jump {
			clear(own)
			return sshTarget{}, &statusError{http.StatusConflict, "서버 주소 변경 후 개인 계정을 다시 등록하세요"}
		}
		target.vm.Username, target.vm.Auth, target.password = private.Username, private.Auth, own
	}
	if network == "vpn" {
		if vm.VPNAddress == "" {
			clear(target.password)
			return sshTarget{}, &statusError{http.StatusBadRequest, "VPN 주소가 없습니다"}
		}
		target.vm.Address, target.vm.Jump = vm.VPNAddress, "" // The VPN route replaces the jump host.
		target.verify = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			return a.store.VerifyAlternateHostKey(vm, key)
		}
	}
	return target, nil
}

func (a *app) terminalContext(session loginSession, token string, interactiveCLI bool) (context.Context, context.CancelFunc) {
	if !interactiveCLI {
		deadline := time.Now().Add(2 * time.Hour)
		if !session.expires.IsZero() && session.expires.Before(deadline) {
			deadline = session.expires
		}
		return context.WithDeadline(session.ctx, deadline)
	}
	ctx, cancel := context.WithCancel(session.ctx)
	if session.expires.IsZero() || a.cluster != nil { // Local OS credential, or a shell closed by sweepShells
		return ctx, cancel
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, ok := a.sessions[token]
	if !ok || !current.valid() {
		cancel()
		return ctx, cancel
	}
	current.openShells++
	a.sessions[token] = current
	return ctx, sync.OnceFunc(func() {
		cancel()
		a.mu.Lock()
		defer a.mu.Unlock()
		if current, ok := a.sessions[token]; ok {
			current.openShells--
			a.sessions[token] = current
			if current.openShells == 0 && !current.valid() {
				current.cancel()
				delete(a.sessions, token)
			}
		}
	})
}

func keepShellAlive(ctx context.Context, client *ssh.Client, ws *websocket.Conn) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				_ = ws.Close()
				return
			}
			if _, _, err := client.SendRequest("keepalive@openssh.com", false, nil); err != nil {
				_ = client.Close()
				return
			}
		}
	}
}

func (a *app) hostKeyCallback(vm infra.VM) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		return a.store.VerifyHostKey(vm, key)
	}
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// connectVM opens SSH to a VM, through its jump host when it has one.
func (a *app) connectVM(ctx context.Context, vm infra.VM, password []byte, verify ssh.HostKeyCallback) (*ssh.Client, net.Conn, error) {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	if vm.Jump == "" {
		return openSSH(ctx, dialer.DialContext, vm, password, verify)
	}
	return openSSH(ctx, func(ctx context.Context, network, address string) (net.Conn, error) {
		jump, secret, err := a.store.SSHCredentials(vm.Jump)
		if err != nil {
			return nil, &jumpError{"정보를 읽지 못했습니다", err}
		}
		defer clear(secret)
		client, transport, err := openSSH(ctx, dialer.DialContext, jump, secret, a.hostKeyCallback(jump))
		if err != nil {
			reason := jump.Alias + "에 연결하지 못했습니다"
			if errors.Is(err, infra.ErrHostKeyChanged) {
				reason = jump.Alias + "의 SSH 서버 키가 이전과 다릅니다"
			}
			return nil, &jumpError{reason, err}
		}
		conn, err := client.DialContext(ctx, network, address)
		if err != nil {
			_ = client.Close()
			return nil, &jumpError{jump.Alias + "에서 이 서버로 연결하지 못했습니다. 주소와 포트, TCP 포워딩 허용 여부를 확인하세요", errJumpRoute}
		}
		return jumpConn{conn, client, transport}, nil
	}, vm, password, verify)
}

var errJumpRoute = errors.New("the jump host could not reach the VM")

type jumpError struct {
	reason string
	cause  error
}

func (e *jumpError) Error() string { return e.reason }
func (e *jumpError) Unwrap() error { return e.cause }

// jumpConn is a connection inside a jump host's SSH connection, which serves nothing else and ends with it.
// SSH channels have no deadlines, so the outer connection keeps them.
type jumpConn struct {
	net.Conn
	client    *ssh.Client
	transport net.Conn
}

func (c jumpConn) SetDeadline(at time.Time) error { return c.transport.SetDeadline(at) }
func (c jumpConn) Close() error                   { return c.client.Close() }

func openSSH(ctx context.Context, dial dialFunc, vm infra.VM, password []byte, verifyHostKey ssh.HostKeyCallback) (*ssh.Client, net.Conn, error) {
	auth := ssh.Password(string(password))
	if vm.Auth == infra.AuthKey {
		signer, err := ssh.ParsePrivateKey(password)
		if err != nil {
			return nil, nil, errors.New("저장된 SSH 키를 읽을 수 없습니다")
		}
		auth = ssh.PublicKeys(signer)
	}
	address := net.JoinHostPort(vm.Address, strconv.Itoa(vm.Port))
	conn, err := dial(ctx, "tcp", address)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	secure, channels, requests, err := ssh.NewClientConn(conn, address, &ssh.ClientConfig{
		User: vm.Username, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: verifyHostKey,
	})
	clear(password)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return ssh.NewClient(secure, channels, requests), conn, nil
}

func runShell(client *ssh.Client, conn net.Conn, ws *websocket.Conn, output *terminalOutput) error {
	shell, err := client.NewSession()
	if err != nil {
		return err
	}
	defer shell.Close()
	input, err := shell.StdinPipe()
	if err != nil {
		return err
	}
	shell.Stdout, shell.Stderr = output, output
	if err := shell.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}); err != nil {
		return err
	}
	if err := shell.Shell(); err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	output.status("ready", "연결됨")
	go func() {
		defer conn.Close()
		for {
			kind, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			switch kind {
			case websocket.BinaryMessage:
				if _, err := input.Write(data); err != nil {
					return
				}
			case websocket.TextMessage:
				var resize struct{ Cols, Rows int }
				if json.Unmarshal(data, &resize) == nil && resize.Cols >= 2 && resize.Cols <= 500 &&
					resize.Rows >= 2 && resize.Rows <= 250 {
					_ = shell.WindowChange(resize.Rows, resize.Cols)
				}
			}
		}
	}()
	err = shell.Wait()
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		output.status("closed", fmt.Sprintf("SSH 세션 종료 (%d)", exit.ExitStatus()))
		return nil
	}
	output.status("closed", "SSH 세션 종료")
	return nil
}

type terminalOutput struct {
	mu sync.Mutex
	ws *websocket.Conn
}

func (o *terminalOutput) Write(data []byte) (int, error) {
	if err := o.send(websocket.BinaryMessage, data); err != nil {
		_ = o.ws.Close()
		return 0, err
	}
	return len(data), nil
}

func (o *terminalOutput) status(state, message string) {
	data, _ := json.Marshal(map[string]string{"state": state, "message": message})
	if err := o.send(websocket.TextMessage, data); err != nil {
		_ = o.ws.Close()
	}
}

func (o *terminalOutput) send(kind int, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.ws.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	return o.ws.WriteMessage(kind, data)
}

func forwardSSH(client *ssh.Client, transport net.Conn, ws *websocket.Conn, port string) error {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("유효하지 않은 포트")
	}
	remote, err := client.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(n)))
	if err != nil {
		return err
	}
	defer remote.Close()
	if err := transport.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if err := ws.WriteJSON(map[string]string{"State": "ready"}); err != nil {
		return err
	}
	go func() {
		defer ws.Close()
		buf := make([]byte, 32768)
		for {
			n, err := remote.Read(buf)
			if n > 0 {
				if ws.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			return nil
		}
		if kind != websocket.BinaryMessage {
			return nil
		}
		if _, err = remote.Write(data); err != nil {
			return nil
		}
	}
}
