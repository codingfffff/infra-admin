package managed

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// Verify returns ErrLoginRequired when the server no longer accepts this login.
func (c Client) Verify(ctx context.Context) error {
	var session struct{ Role string }
	return c.request(ctx, http.MethodGet, "/api/session", nil, &session)
}

// Approval is a login waiting for a signed-in browser.
type Approval struct {
	Secret    string `json:"secret"`
	Code      string `json:"code"`
	ExpiresIn int    `json:"expiresIn"`
}

func (c Client) RequestApproval(ctx context.Context) (Approval, error) {
	device, err := os.Hostname()
	if err != nil {
		device = runtime.GOOS
	}
	body, err := json.Marshal(map[string]string{"device": device})
	if err != nil {
		return Approval{}, err
	}
	var approval Approval
	err = c.request(ctx, http.MethodPost, "/api/cli/authorize", body, &approval)
	if err == nil && (approval.Secret == "" || approval.Code == "") {
		err = errors.New("서버가 브라우저 로그인을 지원하지 않습니다")
	}
	return approval, err
}

// ApprovalURL keeps the code in the fragment, which browsers do not send or log.
func (c Client) ApprovalURL(approval Approval) string {
	return c.URL + "/#cli=" + url.QueryEscape(approval.Code)
}

// AwaitApproval polls until the browser answers or the code expires.
func (c Client) AwaitApproval(ctx context.Context, approval Approval, interval time.Duration) (Client, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(approval.ExpiresIn)*time.Second)
	defer cancel()
	body, err := json.Marshal(map[string]string{"secret": approval.Secret})
	if err != nil {
		return c, err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return c, errors.New("10분 안에 승인하지 않아 로그인을 취소했습니다. 다시 실행하세요")
			}
			return c, ctx.Err()
		case <-ticker.C:
		}
		var response struct{ Token, Role string }
		if err := c.request(ctx, http.MethodPost, "/api/cli/token", body, &response); err != nil {
			return c, err
		}
		if response.Token != "" {
			c.Token, c.Role = response.Token, response.Role
			return c, nil
		}
	}
}

// SignOut ends the login on the server and forgets it here.
func (c Client) SignOut(ctx context.Context) error {
	if err := c.request(ctx, http.MethodPost, "/api/cli/logout", nil, &struct{}{}); err != nil {
		return err
	}
	path, err := profilePath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func OpenBrowser(address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Run()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Run()
	}
	return exec.Command("xdg-open", address).Run()
}
