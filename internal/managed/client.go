package managed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

const DefaultURL = "http://127.0.0.1:8788"

var ErrLoginRequired = errors.New("로그인이 필요합니다. infra-admin login을 실행하세요")

type Client struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Role  string `json:"role,omitempty"`
}

var requestClient = &http.Client{
	Timeout: 12 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

var localHTTP = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialLocal
	client := *requestClient
	client.Transport = transport
	return &client
}()

func dialLocal(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(host, infra.LocalDomain) {
		addr = net.JoinHostPort("127.0.0.1", port)
	} else if !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("HTTP 연결에는 로컬 주소를 사용하세요")
	}
	return (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, network, addr)
}

func VerifyURL(value string) (string, error) {
	uri, err := url.Parse(value)
	if err != nil || uri.Hostname() == "" || uri.User != nil ||
		(uri.Path != "" && uri.Path != "/") || uri.RawQuery != "" || uri.ForceQuery || uri.Fragment != "" {
		return "", errors.New("SSHM Web 서버 주소를 확인하세요")
	}
	localDomain := strings.EqualFold(uri.Hostname(), infra.LocalDomain)
	if localDomain {
		port := uri.Port()
		uri.Host = infra.LocalDomain
		if port != "" {
			uri.Host = net.JoinHostPort(uri.Host, port)
		}
	}
	if uri.Scheme != "https" && (uri.Scheme != "http" ||
		(!net.ParseIP(uri.Hostname()).IsLoopback() && !localDomain)) {
		return "", errors.New("원격 서버에는 HTTPS 주소를 사용하세요")
	}
	return uri.Scheme + "://" + uri.Host, nil
}

func profilePath() (string, error) {
	if path := os.Getenv("SSHM_MANAGED_CONFIG"); path != "" {
		return path, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sshm", "managed.json"), nil
}

func Load() (Client, error) {
	token := os.Getenv("SSHM_MANAGED_TOKEN")
	if path := os.Getenv("SSHM_MANAGED_TOKEN_FILE"); path != "" {
		value, err := os.ReadFile(path)
		if err != nil {
			return Client{}, err
		}
		token = strings.TrimSpace(string(value))
	}
	if token != "" {
		address, err := VerifyURL(os.Getenv("SSHM_MANAGED_URL"))
		return Client{URL: address, Token: token}, err
	}
	path, err := profilePath()
	if err != nil {
		return Client{}, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Client{}, ErrLoginRequired
	}
	if err != nil {
		return Client{}, err
	}
	var client Client
	if err := json.Unmarshal(raw, &client); err != nil {
		return client, err
	}
	client.URL, err = VerifyURL(client.URL)
	return client, err
}

func (c Client) SignIn(ctx context.Context, username string, password []byte) (Client, error) {
	body, err := json.Marshal(map[string]string{"username": username, "password": string(password)})
	if err != nil {
		return c, err
	}
	defer clear(body)
	var response struct{ Token, Role string }
	if err := c.request(ctx, http.MethodPost, "/api/cli/login", body, &response); err != nil {
		return c, err
	}
	if response.Token == "" {
		return c, errors.New("서버에서 로그인 세션을 받지 못했습니다")
	}
	c.Token = response.Token
	c.Role = response.Role
	return c, nil
}

func (c Client) Save() error {
	path, err := profilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := infra.WriteAtomic(path, append(data, '\n'), 0600); err != nil {
		return err
	}
	return dropLocalProfile(c.URL)
}

func (c Client) VMs(ctx context.Context) ([]infra.VM, error) {
	var vms []infra.VM
	err := c.request(ctx, http.MethodGet, "/api/vms", nil, &vms)
	return vms, err
}

func (c Client) Hosts(ctx context.Context) ([]infra.Host, error) {
	var entries []infra.Host
	err := c.request(ctx, http.MethodGet, "/api/hosts", nil, &entries)
	return entries, err
}

type ConnectionReport struct {
	Running bool `json:"running"`
	VMs     map[string]struct {
		Status string `json:"status"`
	} `json:"vms"`
}

func (c Client) CheckVMs(ctx context.Context, start bool) (ConnectionReport, error) {
	var report ConnectionReport
	if start {
		err := c.request(ctx, http.MethodPost, "/api/cli/vms/check", nil, &report)
		return report, err
	}
	err := c.request(ctx, http.MethodGet, "/api/vms/check", nil, &report)
	return report, err
}

const statusTimeout = 25 * time.Second // The server allows a VM 20 seconds.

func (c Client) request(ctx context.Context, method, route string, data []byte, out any) error {
	return c.requestWithin(ctx, requestClient.Timeout, method, route, data, out)
}

func (c Client) requestWithin(ctx context.Context, limit time.Duration, method, route string, data []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+route, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if len(data) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	client := *requestClient
	if req.URL.Scheme == "http" {
		client = *localHTTP
	}
	client.Timeout = limit
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s 서버에 연결할 수 없습니다. 서버가 실행 중인지 확인하세요: %w", c.URL, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return httpError(res)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}

func httpError(response *http.Response) error {
	if response.StatusCode == http.StatusUnauthorized {
		return ErrLoginRequired
	}
	var body struct{ Error string }
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<10)).Decode(&body); err == nil && body.Error != "" {
		return errors.New(body.Error)
	}
	return fmt.Errorf("SSHM Web 서버 응답: %s", response.Status)
}
