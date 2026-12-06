package managed

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/term"
)

func (c Client) RunTerminal(vmID string) error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("SSH 세션을 열려면 터미널에서 실행하세요")
	}
	target, err := url.Parse(c.URL + "/api/cli/vms/" + url.PathEscape(vmID) + "/terminal")
	if err != nil {
		return err
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 8 * time.Second
	if target.Scheme == "https" {
		target.Scheme = "wss"
	} else {
		target.Scheme = "ws"
		dialer.Proxy = nil
		dialer.NetDialContext = dialLocal
	}
	conn, response, err := dialer.Dial(target.String(), http.Header{"Authorization": {"Bearer " + c.Token}})
	if err != nil {
		if response != nil {
			defer response.Body.Close()
			return httpError(response)
		}
		return err
	}
	defer conn.Close()
	mode, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, mode)
	restoreOutput, err := enableTerminalOutput()
	if err != nil {
		return err
	}
	defer restoreOutput()

	done := make(chan struct{})
	defer close(done)
	go sendTerminalInput(conn, done)
	return displayTerminal(conn)
}

func displayTerminal(conn *websocket.Conn) error {
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				return nil
			}
			return err
		}
		if kind == websocket.BinaryMessage {
			if _, err := os.Stdout.Write(data); err != nil {
				return err
			}
			continue
		}
		var status struct{ State, Message string }
		if err := json.Unmarshal(data, &status); err != nil {
			return err
		}
		switch status.State {
		case "error":
			return errors.New(status.Message)
		case "closed":
			return nil
		}
	}
}

func sendTerminalInput(conn *websocket.Conn, done <-chan struct{}) {
	defer conn.Close()
	input := make(chan []byte)
	go func() {
		defer close(input)
		buffer := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buffer)
			if n > 0 {
				select {
				case input <- append([]byte(nil), buffer[:n]...):
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	type size struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	last := size{}
	resize := func() error {
		cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
		current := size{Cols: min(cols, 500), Rows: min(rows, 250)}
		if err != nil || cols < 2 || rows < 2 || current == last {
			return nil
		}
		last = current
		if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
		return conn.WriteJSON(current)
	}
	if resize() != nil {
		return
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case data, ok := <-input:
			if !ok || conn.SetWriteDeadline(time.Now().Add(10*time.Second)) != nil ||
				conn.WriteMessage(websocket.BinaryMessage, data) != nil {
				return
			}
		case <-ticker.C:
			if resize() != nil {
				return
			}
		}
	}
}
