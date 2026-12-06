package managed

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

func (c Client) SyncHosts(ctx context.Context, path string) (bool, error) {
	snapshot, local, err := infra.ReadManagedHosts(path)
	if err != nil {
		return false, err
	}
	state, err := c.syncStatePath(path)
	if err != nil {
		return false, err
	}
	var baseline infra.HostsDocument
	raw, err := os.ReadFile(state)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &baseline); err != nil {
			return false, err
		}
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}
	var document infra.HostsDocument
	if err := c.request(ctx, "GET", "/api/hosts/document", nil, &document); err != nil {
		return false, err
	}
	remote, err := infra.ParseHostsText(document.Text)
	if err != nil {
		return false, err
	}
	localText := infra.HostsText(local)
	if localText != baseline.Text && localText != document.Text {
		base, err := infra.ParseHostsText(baseline.Text)
		if err != nil {
			return false, err
		}
		merged, err := infra.MergeHosts(base, local, remote)
		if err != nil {
			return false, err
		}
		text := infra.HostsText(merged)
		if text != document.Text {
			data, err := json.Marshal(infra.HostsDocument{Text: text, Revision: document.Revision})
			if err != nil {
				return false, err
			}
			if err := c.request(ctx, "PUT", "/api/hosts/document", data, &document); err != nil {
				return false, err
			}
			remote, err = infra.ParseHostsText(document.Text)
			if err != nil {
				return false, err
			}
		}
	}
	changed, err := infra.SyncHostsSnapshot(path, remote, snapshot)
	if err != nil {
		return false, err
	}
	if document != baseline {
		raw, err := json.Marshal(document)
		if err != nil {
			return changed, err
		}
		if err := os.MkdirAll(filepath.Dir(state), 0700); err != nil {
			return changed, err
		}
		if err := infra.WriteAtomic(state, raw, 0600); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func (c Client) syncStatePath(path string) (string, error) {
	if state := os.Getenv("SSHM_MANAGED_SYNC_STATE"); state != "" {
		return state, nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	profile, err := profilePath()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(c.URL + "\x00" + absolute))
	return filepath.Join(filepath.Dir(profile), fmt.Sprintf("hosts-%x.json", sum[:])), nil
}
