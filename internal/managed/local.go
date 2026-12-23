package managed

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

func localProfilePath() (string, error) {
	if path := os.Getenv("SSHM_MANAGED_LOCAL_CONFIG"); path != "" {
		return path, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sshm", "local-cli.json"), nil
}

func readLocalProfile(path string) (Client, error) {
	var client Client
	raw, err := os.ReadFile(path)
	if err != nil {
		return client, err
	}
	if err := json.Unmarshal(raw, &client); err != nil {
		return client, err
	}
	token, err := hex.DecodeString(client.Token)
	if err != nil || len(token) != 32 {
		return Client{}, errors.New("로컬 CLI 인증 파일을 확인하세요")
	}
	clear(token)
	if !isLocalProfileURL(client.URL) {
		return Client{}, errors.New("로컬 CLI 인증은 이 컴퓨터의 루프백 주소에서만 사용할 수 있습니다")
	}
	return client, nil
}

func isLocalProfileURL(address string) bool {
	verified, err := VerifyURL(address)
	if err != nil || verified != address {
		return false
	}
	target, err := url.Parse(verified)
	return err == nil && target.Scheme == "http" && net.ParseIP(target.Hostname()).IsLoopback()
}

// LoadLocalCLI uses a credential provisioned for the local OS user, or an explicit CLI profile.
//
// Both can exist for the same address after the server there is replaced, and only one of them still works.
// The server is asked which, so an old file never hides a valid login.
func LoadLocalCLI(ctx context.Context) (Client, error) {
	preferred, err := preferredProfile()
	if err != nil {
		return preferred, err
	}
	if err = preferred.Verify(ctx); !errors.Is(err, ErrLoginRequired) {
		return preferred, err
	}
	explicit, loadErr := Load()
	if loadErr != nil || explicit == preferred || explicit.URL != preferred.URL {
		return preferred, err
	}
	return explicit, explicit.Verify(ctx)
}

func preferredProfile() (Client, error) {
	profile, err := Load()
	if err != nil && !errors.Is(err, ErrLoginRequired) {
		return Client{}, err
	}
	if err == nil {
		target, _ := url.Parse(profile.URL) // Load validates the profile URL.
		localDomain := target.Scheme == "http" && target.Hostname() == infra.LocalDomain
		if profile.Role == "user" || (!isLocalProfileURL(profile.URL) && !localDomain) {
			return profile, nil
		}
	}
	path, pathErr := localProfilePath()
	if pathErr != nil {
		return Client{}, pathErr
	}
	local, localErr := readLocalProfile(path)
	if errors.Is(localErr, os.ErrNotExist) {
		return profile, err
	}
	return local, localErr
}

// dropLocalProfile lets an explicit login replace the automatic credential for the same address.
// It would otherwise hide the login once another server, such as Docker Compose, uses that address.
func dropLocalProfile(address string) error {
	path, err := localProfilePath()
	if err != nil {
		return err
	}
	local, err := readLocalProfile(path)
	if err != nil || local.URL != address {
		return nil
	}
	return os.Remove(path)
}

// ProvisionLocalCLI establishes a credential readable by the user running the local server.
func ProvisionLocalCLI(address string) (Client, error) {
	if !isLocalProfileURL(address) {
		return Client{}, errors.New("로컬 CLI 주소를 확인하세요")
	}
	path, err := localProfilePath()
	if err != nil {
		return Client{}, err
	}
	client, err := readLocalProfile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Client{}, err
	}
	if client.URL == address {
		return client, nil
	}
	if client.Token == "" {
		client.Token, err = infra.RandomToken(32)
		if err != nil {
			return Client{}, err
		}
	}
	client.URL = address
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return Client{}, err
	}
	raw, err := json.Marshal(client)
	if err != nil {
		return Client{}, err
	}
	return client, infra.WriteAtomic(path, append(raw, '\n'), 0600)
}
