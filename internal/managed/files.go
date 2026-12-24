package managed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Upload sends a local file and returns where the VM saved it. A target folder gets the file under its own name.
func (c Client) Upload(ctx context.Context, id, local, remote string, overwrite bool) (string, error) {
	file, err := os.Open(local)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("파일만 전송할 수 있습니다. 폴더는 압축한 뒤 전송하세요")
	}
	query := url.Values{"path": {remote}, "name": {filepath.Base(local)}}
	if overwrite {
		query.Set("overwrite", "1")
	}
	res, err := c.transfer(ctx, http.MethodPut, id, query, file, info.Size())
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return "", forceHint(res)
	}
	var saved struct{ Path string }
	err = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&saved)
	return saved.Path, err
}

func forceHint(res *http.Response) error {
	err := httpError(res)
	if res.StatusCode == http.StatusConflict && strings.Contains(err.Error(), "같은 이름의 파일") {
		return fmt.Errorf("%w. 바꾸려면 --force를 사용하세요", err)
	}
	return err
}

// Download saves a file of the VM. The file appears under its name only once it is complete.
func (c Client) Download(ctx context.Context, id, remote, local string, overwrite bool) (string, error) {
	if info, err := os.Stat(local); err == nil && info.IsDir() {
		name := path.Base(remote)
		if name == "." || name == ".." || name == "/" || strings.ContainsAny(name, `/\`) {
			return "", errors.New("내려받을 파일을 확인하세요")
		}
		local = filepath.Join(local, name)
	}
	if _, err := os.Lstat(local); err == nil && !overwrite {
		return "", fmt.Errorf("%s 파일이 이미 있습니다. 바꾸려면 --force를 사용하세요", local)
	}
	res, err := c.transfer(ctx, http.MethodGet, id, url.Values{"path": {remote}}, nil, 0)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", httpError(res)
	}
	file, err := os.CreateTemp(filepath.Dir(local), ".infra-download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, err = io.Copy(file, res.Body)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", fmt.Errorf("전송이 중단되었습니다: %w", err)
	}
	return local, os.Rename(file.Name(), local)
}

// transfer has no time limit of its own. The server ends one that stops moving.
func (c Client) transfer(ctx context.Context, method, id string, query url.Values, body io.Reader, size int64) (*http.Response, error) {
	query.Set("network", os.Getenv("INFRA_NETWORK"))
	req, err := http.NewRequestWithContext(ctx, method, c.URL+"/api/cli/vms/"+url.PathEscape(id)+"/files/content?"+query.Encode(), body)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	} else {
		req.Body = nil
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	client := *requestClient
	if req.URL.Scheme == "http" {
		client = *localHTTP
	}
	client.Timeout = 0
	return client.Do(req)
}

type Usage struct{ Total, Used uint64 }

func (u Usage) Text() string {
	return fmt.Sprintf("%.0f%% (%s / %s)", 100*float64(u.Used)/float64(max(1, u.Total)), SizeText(u.Used), SizeText(u.Total))
}

type Status struct {
	System, Kernel string
	Uptime         int64
	Load           []float64
	CPUs           int
	CPU            *float64
	Memory, Swap   *Usage
	Disks          []struct {
		Usage
		Mount   string
		Percent int
	}
}

func (c Client) Status(ctx context.Context, id string) (Status, error) {
	var status Status
	query := url.Values{"network": {os.Getenv("INFRA_NETWORK")}}
	err := c.requestWithin(ctx, statusTimeout, http.MethodGet, "/api/cli/vms/"+url.PathEscape(id)+"/status?"+query.Encode(), nil, &status)
	return status, err
}

func SizeText(bytes uint64) string {
	value, unit := float64(bytes), 0
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	for value >= 1024 && unit < len(units)-1 {
		value, unit = value/1024, unit+1
	}
	if unit == 0 {
		return fmt.Sprintf("%dB", bytes)
	}
	return fmt.Sprintf("%.1f%s", value, units[unit])
}
