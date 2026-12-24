package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

// connectCluster returns nil when no shared storage is configured.
func connectCluster() (*cluster, error) {
	databaseURL, redisURL := os.Getenv("SSHM_WEB_DATABASE_URL"), os.Getenv("SSHM_WEB_REDIS_URL")
	if databaseURL == "" && redisURL == "" {
		return nil, nil
	}
	if databaseURL == "" || redisURL == "" {
		return nil, errors.New("SSHM_WEB_DATABASE_URL과 SSHM_WEB_REDIS_URL을 함께 설정하세요")
	}
	return openCluster(databaseURL, redisURL)
}

func keyPath(dir string) string {
	return envOr("SSHM_WEB_KEY_FILE", filepath.Join(dir, "ssh.key"))
}

// openFiles loads the stores of a standalone server.
func (a *app) openFiles(dir string) error {
	var err error
	if a.store, err = infra.OpenInventory(inventoryPath(), keyPath(dir)); err != nil {
		return err
	}
	if a.personal, err = infra.OpenInventory(filepath.Join(dir, "personal.json"), keyPath(dir)); err != nil {
		return err
	}
	if a.hostDocuments, err = infra.OpenHostsDocuments(filepath.Join(dir, "hosts.json"), a.store); err != nil {
		return err
	}
	if a.admin, err = openAdmin(a.adminFile); err != nil {
		return err
	}
	if a.users, err = openUsers(filepath.Join(filepath.Dir(a.adminFile), "users.json")); err != nil {
		return fmt.Errorf("사용자 계정 읽기: %w", err)
	}
	if err = a.audit.load(filepath.Join(dir, "audit.json")); err != nil {
		return err
	}
	if err = a.projects.load(filepath.Join(dir, "projects.json")); err != nil {
		return err
	}
	if err = a.uses.load(filepath.Join(dir, "favorites.json")); err != nil {
		return err
	}
	if err = a.alerts.load(filepath.Join(dir, "alerts.json")); err != nil {
		return err
	}
	return a.activity.load(filepath.Join(dir, "connections.json"))
}

// openShared uses PostgreSQL and Redis. Only the api service may create the encryption key, and only before any VM exists.
func (a *app) openShared(createKey bool) error {
	shared, personal := sharedInventory{a.cluster, "shared"}, sharedInventory{a.cluster, "personal"}
	if createKey {
		for _, inventory := range []sharedInventory{shared, personal} {
			data, err := inventory.Read()
			if err != nil {
				return err
			}
			createKey = createKey && len(data.VMs) == 0
		}
	}
	path := keyPath(filepath.Dir(inventoryPath()))
	var err error
	if a.store, err = infra.OpenSharedInventory(shared, path, createKey); err != nil {
		return err
	}
	if a.personal, err = infra.OpenSharedInventory(personal, path, false); err != nil {
		return err
	}
	a.hostDocuments = infra.OpenSharedHostsDocuments(sharedHosts{a.cluster}, a.store)
	a.users = &userStore{db: a.cluster}
	a.activity.db = a.cluster
	a.audit.db = a.cluster
	a.projects.db = a.cluster
	a.uses.db = a.cluster
	a.alerts.db = a.cluster
	a.checks.db = a.cluster.redis
	return nil
}

// importFiles copies a standalone server's data folder into an empty cluster. The folder is only read.
func importFiles(dir string) error {
	c, err := connectCluster()
	if err != nil {
		return err
	}
	if c == nil {
		return errors.New("import에는 SSHM_WEB_DATABASE_URL과 SSHM_WEB_REDIS_URL이 필요합니다")
	}
	defer c.close()
	target := &app{cluster: c}
	if err := target.openShared(true); err != nil {
		return err
	}
	return target.importFrom(dir)
}

func (a *app) importFrom(dir string) error {
	source := &app{adminFile: filepath.Join(dir, "admin.json")}
	for _, name := range []string{"vms.json", "ssh.key"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("가져올 데이터 확인: %w", err)
		}
	}
	var err error
	if source.store, err = infra.OpenInventory(filepath.Join(dir, "vms.json"), filepath.Join(dir, "ssh.key")); err != nil {
		return err
	}
	if source.personal, err = infra.OpenInventory(filepath.Join(dir, "personal.json"), filepath.Join(dir, "ssh.key")); err != nil {
		return err
	}
	if source.hostDocuments, err = infra.OpenHostsDocuments(filepath.Join(dir, "hosts.json"), source.store); err != nil {
		return err
	}
	if source.admin, err = openAdmin(source.adminFile); err != nil {
		return err
	}
	if source.users, err = openUsers(filepath.Join(dir, "users.json")); err != nil {
		return err
	}
	if err = source.activity.load(filepath.Join(dir, "connections.json")); err != nil {
		return err
	}
	if err = source.audit.load(filepath.Join(dir, "audit.json")); err != nil {
		return err
	}
	if err = source.projects.load(filepath.Join(dir, "projects.json")); err != nil {
		return err
	}
	if err = source.uses.load(filepath.Join(dir, "favorites.json")); err != nil {
		return err
	}
	if err = source.alerts.load(filepath.Join(dir, "alerts.json")); err != nil {
		return err
	}
	// The VM list goes first because it refuses a target that is already in use.
	if err = a.store.ImportFrom(source.store); err != nil {
		return err
	}
	if err = a.personal.ImportFrom(source.personal); err != nil {
		return err
	}
	if err = a.hostDocuments.ImportFrom(source.hostDocuments); err != nil {
		return err
	}
	current, err := a.cluster.admin()
	if err != nil {
		return err
	}
	if current.Username == "" && source.admin.Username != "" {
		if err = a.cluster.saveAdmin(source.admin); err != nil {
			return err
		}
	}
	for _, user := range source.users.data {
		if err = a.cluster.insertUser(user); err != nil {
			return fmt.Errorf("사용자 %s: %w", user.Username, err)
		}
	}
	if err = a.projects.update(func(data *projectData) error { *data = source.projects.data; return nil }); err != nil {
		return err
	}
	alerts := source.alerts.data.clone()
	for index := range alerts.Channels {
		item := &alerts.Channels[index]
		address, err := source.openAlertURL(*item)
		if err != nil {
			return err
		}
		if item.URL, err = a.store.Seal(item.context(), []byte(address)); err != nil {
			return err
		}
	}
	if err = a.alerts.update(func(data *alertData) error { *data = alerts; return nil }); err != nil {
		return err
	}
	for user, uses := range source.uses.data {
		for _, use := range uses {
			if use.Favorite {
				err = a.cluster.setFavorite(user, use.ID, true)
			}
			if err == nil && use.Connected != nil {
				err = a.cluster.markConnected(user, use.ID, *use.Connected)
			}
			if err != nil {
				return err
			}
		}
	}
	for _, event := range source.activity.recent {
		if event.Ended == nil { // The standalone server recorded no end time.
			event.Ended = &event.Started
		}
		if err = a.cluster.insertConnection(event); err != nil {
			return err
		}
	}
	for _, entry := range source.audit.entries {
		if err = a.cluster.insertAudit(entry); err != nil {
			return err
		}
	}
	if err = a.adoptGroups(); err != nil {
		return err
	}
	vms, err := a.store.List()
	if err != nil {
		return err
	}
	fmt.Printf("VM %d개, 사용자 %d명, 접속 이력 %d건을 가져왔습니다.\n", len(vms), len(source.users.data), len(source.activity.recent))
	return nil
}
