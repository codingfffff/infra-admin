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
	if !a.mayConnect(session, r.PathValue("id")) {
		writeError(w, http.StatusForbidden, "이 VM에 접속할 권한이 없습니다")
		return
	}
	vm, password, err := a.store.SSHCredentials(r.PathValue("id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer clear(password)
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
	ctx, cancel := context.WithTimeout(session.ctx, 2*time.Hour)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stop()
	output := &terminalOutput{ws: ws}
	verifyHostKey := a.hostKeyCallback(vm)
	if err := connectShell(ctx, vm, password, verifyHostKey, ws, output); err != nil && ctx.Err() == nil {
		log.Printf("SSH 연결 실패: %s (%T)", vm.Alias, err)
		message := "SSH 연결에 실패했습니다. 주소와 SSH 계정·비밀번호를 확인하세요."
		if errors.Is(err, infra.ErrHostKeyChanged) {
			message = infra.ErrHostKeyChanged.Error()
		}
		output.status("error", message)
	}
}

func connectShell(ctx context.Context, vm infra.VM, password []byte, verifyHostKey ssh.HostKeyCallback, ws *websocket.Conn, output *terminalOutput) error {
	client, conn, err := openSSH(ctx, vm, password, verifyHostKey)
	if err != nil {
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return runShell(client, conn, ws, output)
}

func (a *app) hostKeyCallback(vm infra.VM) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		return a.store.VerifyHostKey(vm, key)
	}
}

func openSSH(ctx context.Context, vm infra.VM, password []byte, verifyHostKey ssh.HostKeyCallback) (*ssh.Client, net.Conn, error) {
	address := net.JoinHostPort(vm.Address, strconv.Itoa(vm.Port))
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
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
		User: vm.Username, Auth: []ssh.AuthMethod{ssh.Password(string(password))}, HostKeyCallback: verifyHostKey,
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
