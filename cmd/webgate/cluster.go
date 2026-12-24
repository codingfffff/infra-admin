package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

//go:embed schema.sql
var schema string

// cluster holds the storage shared by the api and gateway services. It is nil when webgate runs alone on local files.
type cluster struct {
	db    *pgxpool.Pool
	redis *redis.Client

	mu     sync.Mutex
	shells map[string]liveShell
}

// The storage interfaces carry no request context, so each operation gets its own limit.
func storageContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func openCluster(databaseURL, redisURL string) (*cluster, error) {
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("SSHM_WEB_REDIS_URL: %w", err)
	}
	db, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		return nil, fmt.Errorf("SSHM_WEB_DATABASE_URL: %w", err)
	}
	c := &cluster{db: db, redis: redis.NewClient(options), shells: make(map[string]liveShell)}
	if err = c.ping(); err == nil {
		err = c.migrate()
	}
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *cluster) close() {
	c.db.Close()
	_ = c.redis.Close()
}

func (c *cluster) ping() error {
	ctx, cancel := storageContext()
	defer cancel()
	if err := c.db.Ping(ctx); err != nil {
		return fmt.Errorf("PostgreSQL 연결: %w", err)
	}
	if err := c.redis.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("Redis 연결: %w", err)
	}
	return nil
}

func (c *cluster) migrate() error {
	return c.exclusive("schema", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

// exclusive runs one transaction at a time per name across all services.
func (c *cluster) exclusive(name string, run func(context.Context, pgx.Tx) error) error {
	ctx, cancel := storageContext()
	defer cancel()
	return pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "infra:"+name); err != nil {
			return err
		}
		return run(ctx, tx)
	})
}

func (a *app) health(w http.ResponseWriter, _ *http.Request) {
	if a.cluster != nil {
		if err := a.cluster.ping(); err != nil {
			writeError(w, http.StatusServiceUnavailable, "저장소에 연결할 수 없습니다")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// shortcut: every read loads the whole scope, move to per-row queries when an inventory reaches thousands of VMs.
type sharedInventory struct {
	*cluster
	scope string
}

func (s sharedInventory) load(ctx context.Context, q querier) (infra.InventoryData, error) {
	var data infra.InventoryData
	rows, err := q.Query(ctx, `SELECT id, alias, address, port, username, group_name, workspace, owner, notes, vpn_address,
		hosts_ip, skip_hosts, tags, host_key, encrypted_password, auth, env, jump FROM vms WHERE scope = $1 ORDER BY position`, s.scope)
	if err != nil {
		return data, err
	}
	data.VMs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (infra.Record, error) {
		var r infra.Record
		err := row.Scan(&r.ID, &r.Alias, &r.Address, &r.Port, &r.Username, &r.Group, &r.Workspace, &r.Owner, &r.Notes, &r.VPNAddress,
			&r.HostsIP, &r.SkipHosts, &r.Tags, &r.HostKey, &r.EncryptedPassword, &r.Auth, &r.Env, &r.Jump)
		return r, err
	})
	if err != nil {
		return data, err
	}
	rows, err = q.Query(ctx, "SELECT name FROM vm_groups WHERE scope = $1 ORDER BY position", s.scope)
	if err != nil {
		return data, err
	}
	data.Groups, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return data, err
}

func (s sharedInventory) Read() (infra.InventoryData, error) {
	ctx, cancel := storageContext()
	defer cancel()
	return s.load(ctx, s.db)
}

func (s sharedInventory) Update(change func(*infra.InventoryData) error) error {
	return s.exclusive("inventory:"+s.scope, func(ctx context.Context, tx pgx.Tx) error {
		before, err := s.load(ctx, tx)
		if err != nil {
			return err
		}
		after := infra.InventoryData{VMs: slices.Clone(before.VMs), Groups: slices.Clone(before.Groups)}
		if err := change(&after); err != nil {
			return err
		}
		previous := make(map[string]infra.Record, len(before.VMs))
		for _, item := range before.VMs {
			previous[item.ID] = item
		}
		batch := &pgx.Batch{}
		keep := make([]string, 0, len(after.VMs))
		for _, item := range after.VMs {
			keep = append(keep, item.ID)
		}
		batch.Queue("DELETE FROM vms WHERE scope = $1 AND NOT id = ANY($2)", s.scope, keep)
		for _, r := range after.VMs {
			if old, ok := previous[r.ID]; ok && reflect.DeepEqual(old, r) {
				continue
			}
			if r.Tags == nil {
				r.Tags = []string{}
			}
			batch.Queue(`INSERT INTO vms (id, scope, alias, address, port, username, group_name, workspace, owner, notes, vpn_address,
				hosts_ip, skip_hosts, tags, host_key, encrypted_password, auth, env, jump)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
				ON CONFLICT (id) DO UPDATE SET alias = excluded.alias, address = excluded.address, port = excluded.port,
				username = excluded.username, group_name = excluded.group_name, workspace = excluded.workspace, owner = excluded.owner,
				notes = excluded.notes, vpn_address = excluded.vpn_address, hosts_ip = excluded.hosts_ip, skip_hosts = excluded.skip_hosts,
				tags = excluded.tags, host_key = excluded.host_key, encrypted_password = excluded.encrypted_password, auth = excluded.auth,
				env = excluded.env, jump = excluded.jump`,
				r.ID, s.scope, r.Alias, r.Address, r.Port, r.Username, r.Group, r.Workspace, r.Owner, r.Notes, r.VPNAddress,
				r.HostsIP, r.SkipHosts, r.Tags, r.HostKey, r.EncryptedPassword, r.Auth, r.Env, r.Jump)
		}
		if !slices.Equal(before.Groups, after.Groups) {
			batch.Queue("DELETE FROM vm_groups WHERE scope = $1", s.scope)
			for position, name := range after.Groups {
				batch.Queue("INSERT INTO vm_groups (scope, name, position) VALUES ($1, $2, $3)", s.scope, name, position)
			}
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

type sharedHosts struct{ *cluster }

func (s sharedHosts) load(ctx context.Context, q querier) (infra.HostOverrides, error) {
	rows, err := q.Query(ctx, "SELECT alias, group_name, ip FROM hosts_overrides")
	if err != nil {
		return nil, err
	}
	overrides := make(infra.HostOverrides)
	var alias string
	var group, ip *string
	_, err = pgx.ForEachRow(rows, []any{&alias, &group, &ip}, func() error {
		overrides[alias] = nil
		if group != nil && ip != nil {
			overrides[alias] = &infra.Host{Alias: alias, Group: *group, IP: *ip}
		}
		return nil
	})
	return overrides, err
}

func (s sharedHosts) Read() (infra.HostOverrides, error) {
	ctx, cancel := storageContext()
	defer cancel()
	return s.load(ctx, s.db)
}

func (s sharedHosts) Update(change func(infra.HostOverrides) (infra.HostOverrides, error)) error {
	return s.exclusive("hosts", func(ctx context.Context, tx pgx.Tx) error {
		current, err := s.load(ctx, tx)
		if err != nil {
			return err
		}
		next, err := change(current)
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		batch.Queue("DELETE FROM hosts_overrides")
		for alias, host := range next {
			var group, ip *string
			if host != nil {
				group, ip = &host.Group, &host.IP
			}
			batch.Queue("INSERT INTO hosts_overrides (alias, group_name, ip) VALUES ($1, $2, $3)", alias, group, ip)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

func (c *cluster) projectData() (projectData, error) {
	ctx, cancel := storageContext()
	defer cancel()
	return loadProjects(ctx, c.db)
}

func loadProjects(ctx context.Context, q querier) (projectData, error) {
	var data projectData
	rows, err := q.Query(ctx, "SELECT name, description, accepting FROM projects ORDER BY name")
	if err != nil {
		return data, err
	}
	if data.Projects, err = pgx.CollectRows(rows, pgx.RowToStructByPos[project]); err != nil {
		return data, err
	}
	rows, err = q.Query(ctx, `SELECT id, username, project, reason, days, status, created, decided_by, decided_at
		FROM join_requests ORDER BY created, id`)
	if err != nil {
		return data, err
	}
	if data.Requests, err = pgx.CollectRows(rows, pgx.RowToStructByPos[joinRequest]); err != nil {
		return data, err
	}
	rows, err = q.Query(ctx, "SELECT id, project, name, url, description FROM shortcuts")
	if err != nil {
		return data, err
	}
	if data.Shortcuts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[shortcut]); err != nil {
		return data, err
	}
	rows, err = q.Query(ctx, "SELECT id, mine, username, project, name, command FROM commands")
	if err != nil {
		return data, err
	}
	data.Commands, err = pgx.CollectRows(rows, pgx.RowToStructByPos[savedCommand])
	return data, err
}

func (c *cluster) updateProjects(change func(*projectData) error) error {
	return c.exclusive("projects", func(ctx context.Context, tx pgx.Tx) error {
		data, err := loadProjects(ctx, tx)
		if err != nil {
			return err
		}
		if err := change(&data); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		batch.Queue("DELETE FROM projects")
		batch.Queue("DELETE FROM join_requests")
		batch.Queue("DELETE FROM shortcuts")
		batch.Queue("DELETE FROM commands")
		for _, p := range data.Projects {
			batch.Queue("INSERT INTO projects (name, description, accepting) VALUES ($1, $2, $3)", p.Name, p.Description, p.Accepting)
		}
		for _, q := range data.Requests {
			batch.Queue(`INSERT INTO join_requests (id, username, project, reason, days, status, created, decided_by, decided_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				q.ID, q.Username, q.Project, q.Reason, q.Days, q.Status, q.Created, q.DecidedBy, q.DecidedAt)
		}
		for _, s := range data.Shortcuts {
			batch.Queue("INSERT INTO shortcuts (id, project, name, url, description) VALUES ($1, $2, $3, $4, $5)",
				s.ID, s.Project, s.Name, s.URL, s.Description)
		}
		for _, c := range data.Commands {
			batch.Queue("INSERT INTO commands (id, mine, username, project, name, command) VALUES ($1, $2, $3, $4, $5, $6)",
				c.ID, c.Mine, c.User, c.Project, c.Name, c.Command)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

func (c *cluster) alertData() (alertData, error) {
	ctx, cancel := storageContext()
	defer cancel()
	return loadAlerts(ctx, c.db)
}

func loadAlerts(ctx context.Context, q querier) (alertData, error) {
	var data alertData
	rows, err := q.Query(ctx, "SELECT id, project, name, url, last_sent, last_error FROM alert_channels ORDER BY name, id")
	if err != nil {
		return data, err
	}
	if data.Channels, err = pgx.CollectRows(rows, pgx.RowToStructByPos[alertChannel]); err != nil {
		return data, err
	}
	rows, err = q.Query(ctx, "SELECT id, vm_id, vm, status, failures, started, ended FROM incidents ORDER BY started, id")
	if err != nil {
		return data, err
	}
	data.Incidents, err = pgx.CollectRows(rows, pgx.RowToStructByPos[incident])
	return data, err
}

func (c *cluster) updateAlerts(change func(*alertData) error) error {
	return c.exclusive("alerts", func(ctx context.Context, tx pgx.Tx) error {
		before, err := loadAlerts(ctx, tx)
		if err != nil {
			return err
		}
		after := before.clone()
		if err := change(&after); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		if !reflect.DeepEqual(before.Channels, after.Channels) {
			batch.Queue("DELETE FROM alert_channels")
			for _, item := range after.Channels {
				batch.Queue("INSERT INTO alert_channels (id, project, name, url, last_sent, last_error) VALUES ($1, $2, $3, $4, $5, $6)",
					item.ID, item.Project, item.Name, item.URL, item.LastSent, item.LastError)
			}
		}
		saved := make(map[string]incident, len(before.Incidents))
		for _, item := range before.Incidents {
			saved[item.ID] = item
		}
		for _, item := range after.Incidents {
			if old, ok := saved[item.ID]; !ok || !reflect.DeepEqual(old, item) {
				batch.Queue(`INSERT INTO incidents (id, vm_id, vm, status, failures, started, ended) VALUES ($1, $2, $3, $4, $5, $6, $7)
					ON CONFLICT (id) DO UPDATE SET vm = excluded.vm, status = excluded.status, failures = excluded.failures, ended = excluded.ended`,
					item.ID, item.VMID, item.VM, item.Status, item.Failures, item.Started, item.Ended)
			}
			delete(saved, item.ID)
		}
		for id := range saved {
			batch.Queue("DELETE FROM incidents WHERE id = $1", id)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

func (c *cluster) serverUses(user string) ([]serverUse, error) {
	ctx, cancel := storageContext()
	defer cancel()
	rows, err := c.db.Query(ctx, "SELECT vm_id, favorite, connected FROM server_uses WHERE username = $1", user)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[serverUse])
}

func (c *cluster) setFavorite(user, vmID string, favorite bool) error {
	return c.saveUse(`INSERT INTO server_uses (username, vm_id, favorite) SELECT $1, id, $3 FROM vms WHERE id = $2
		ON CONFLICT (username, vm_id) DO UPDATE SET favorite = excluded.favorite`, user, vmID, favorite)
}

func (c *cluster) markConnected(user, vmID string, at time.Time) error {
	return c.saveUse(`INSERT INTO server_uses (username, vm_id, connected) SELECT $1, id, $3 FROM vms WHERE id = $2
		ON CONFLICT (username, vm_id) DO UPDATE SET connected = excluded.connected`, user, vmID, at)
}

func (c *cluster) forgetUses(user string) error {
	return c.saveUse("DELETE FROM server_uses WHERE username = $1", user)
}

func (c *cluster) saveUse(query string, args ...any) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.db.Exec(ctx, query, args...)
	return err
}

func (c *cluster) admin() (adminCredentials, error) {
	ctx, cancel := storageContext()
	defer cancel()
	var admin adminCredentials
	err := c.db.QueryRow(ctx, "SELECT username, password_hash FROM admin").Scan(&admin.Username, &admin.Hash)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return admin, err
}

func (c *cluster) saveAdmin(admin adminCredentials) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.db.Exec(ctx, `INSERT INTO admin (username, password_hash) VALUES ($1, $2)
		ON CONFLICT (singleton) DO UPDATE SET username = excluded.username, password_hash = excluded.password_hash`, admin.Username, admin.Hash)
	return err
}

func (c *cluster) users(where string, args ...any) ([]registeredUser, error) {
	ctx, cancel := storageContext()
	defer cancel()
	return queryUsers(ctx, c.db, where, args...)
}

func queryUsers(ctx context.Context, q querier, where string, args ...any) ([]registeredUser, error) {
	rows, err := q.Query(ctx, "SELECT username, name, phone, organization, password_hash, vm_ids, memberships, is_admin, disabled, must_change, last_login FROM users "+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (registeredUser, error) {
		var u registeredUser
		err := row.Scan(&u.Username, &u.Name, &u.Phone, &u.Organization, &u.Hash, &u.VMIDs, &u.Memberships, &u.Admin, &u.Disabled, &u.MustChange, &u.LastLogin)
		return u, err
	})
}

func (c *cluster) insertUser(user registeredUser) error {
	ctx, cancel := storageContext()
	defer cancel()
	if user.VMIDs == nil {
		user.VMIDs = []string{}
	}
	if user.Memberships == nil {
		user.Memberships = []membership{}
	}
	result, err := c.db.Exec(ctx, `INSERT INTO users (username, name, phone, organization, password_hash, vm_ids, memberships,
		is_admin, disabled, must_change, last_login) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT DO NOTHING`,
		user.Username, user.Name, user.Phone, user.Organization, user.Hash, user.VMIDs, user.Memberships,
		user.Admin, user.Disabled, user.MustChange, user.LastLogin)
	if err == nil && result.RowsAffected() == 0 {
		return errDuplicateUser
	}
	return err
}

// changeUser applies a change to one locked row.
func (c *cluster) changeUser(name string, change func(*registeredUser)) error {
	ctx, cancel := storageContext()
	defer cancel()
	return pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		found, err := queryUsers(ctx, tx, "WHERE username = $1 FOR UPDATE", name)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return errUserNotFound
		}
		user := found[0]
		change(&user)
		_, err = tx.Exec(ctx, `UPDATE users SET password_hash = $2, vm_ids = $3, memberships = $4, is_admin = $5, disabled = $6,
			must_change = $7, last_login = $8 WHERE username = $1`,
			name, user.Hash, user.VMIDs, user.Memberships, user.Admin, user.Disabled, user.MustChange, user.LastLogin)
		return err
	})
}

func (c *cluster) deleteUser(name string) error {
	ctx, cancel := storageContext()
	defer cancel()
	result, err := c.db.Exec(ctx, "DELETE FROM users WHERE username = $1", name)
	if err == nil && result.RowsAffected() == 0 {
		return errUserNotFound
	}
	return err
}

// shortcut: connection rows are kept forever and the page shows the latest 1000, add retention and paging when that is too few.
func (c *cluster) connections() ([]connectionEvent, error) {
	ctx, cancel := storageContext()
	defer cancel()
	rows, err := c.db.Query(ctx, `SELECT id, vm_id, vm, username, channel,
		CASE WHEN ended IS NULL AND seen < now() - interval '1 minute' THEN '서버 재시작' ELSE status END, started, ended
		FROM connections ORDER BY started DESC LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[connectionEvent])
}

func (c *cluster) insertConnection(event connectionEvent) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.db.Exec(ctx, `INSERT INTO connections (id, vm_id, vm, username, channel, status, started, ended)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		event.ID, event.VMID, event.VM, event.User, event.Channel, event.Status, event.Started, event.Ended)
	return err
}

func (c *cluster) updateConnection(id, status string, finished bool) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.db.Exec(ctx, `UPDATE connections SET status = CASE WHEN status = '관리자 종료' THEN status ELSE $2 END,
		ended = CASE WHEN $3 THEN now() ELSE ended END WHERE id = $1`, id, status, finished)
	return err
}

// endConnection asks the gateway that owns the connection to close it. It reports false if the connection already ended.
func (c *cluster) endConnection(id string) (bool, error) {
	ctx, cancel := storageContext()
	defer cancel()
	result, err := c.db.Exec(ctx, `UPDATE connections SET status = '관리자 종료'
		WHERE id = $1 AND ended IS NULL AND seen >= now() - interval '1 minute'`, id)
	if err != nil || result.RowsAffected() == 0 {
		return false, err
	}
	return true, c.redis.Set(ctx, "infra:kill:"+id, 1, 24*time.Hour).Err()
}

func (c *cluster) insertAudit(e auditEntry) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.db.Exec(ctx, "INSERT INTO audit (at, actor, action, target) VALUES ($1, $2, $3, $4)", e.At, e.Actor, e.Action, e.Target)
	return err
}

func (c *cluster) audits() ([]auditEntry, error) {
	ctx, cancel := storageContext()
	defer cancel()
	rows, err := c.db.Query(ctx, "SELECT at, actor, action, target FROM audit ORDER BY id DESC LIMIT 1000")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[auditEntry])
}
