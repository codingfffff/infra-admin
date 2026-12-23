package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// sharedSession is the Redis form of a login. Raising the user's epoch invalidates all of that user's logins at once.
type sharedSession struct {
	User    string
	CLI     bool
	Epoch   int64
	Expires time.Time
}

func sessionKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "infra:session:" + hex.EncodeToString(sum[:])
}

func epochKey(user string) string { return "infra:epoch:" + user }

func (c *cluster) epoch(ctx context.Context, user string) (int64, error) {
	epoch, err := c.redis.Get(ctx, epochKey(user)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return epoch, err
}

// sessionEpoch must be read before the password hash it will vouch for, so a concurrent password change wins.
func (a *app) sessionEpoch(user string) (int64, error) {
	if a.cluster == nil {
		return 0, nil
	}
	ctx, cancel := storageContext()
	defer cancel()
	return a.cluster.epoch(ctx, user)
}

func (c *cluster) findSession(token string) (loginSession, bool) {
	if token == "" {
		return loginSession{}, false
	}
	ctx, cancel := storageContext()
	defer cancel()
	key := sessionKey(token)
	raw, err := c.redis.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return loginSession{}, false
	}
	var saved sharedSession
	var epoch int64
	if err == nil {
		err = json.Unmarshal(raw, &saved)
	}
	if err == nil {
		epoch, err = c.epoch(ctx, saved.User)
	}
	if err != nil {
		log.Printf("세션 조회 실패: %v", err)
		return loginSession{}, false
	}
	session := loginSession{expires: saved.Expires, ctx: context.Background(), cancel: func() {}, cli: saved.CLI, user: saved.User, epoch: saved.Epoch, key: key}
	return session, epoch == saved.Epoch
}

func (c *cluster) saveSession(w http.ResponseWriter, token string, cli bool, user, previous string, epoch int64) bool {
	replaced, ok := c.findSession(previous)
	rotates := ok && replaced.cli && replaced.user == user
	ctx, cancel := storageContext()
	defer cancel()
	now := time.Now()
	index := "infra:user-sessions:" + user
	if err := c.redis.ZRemRangeByScore(ctx, index, "-inf", strconv.FormatInt(now.Unix(), 10)).Err(); err != nil {
		writeStoreError(w, err)
		return false
	}
	count, err := c.redis.ZCard(ctx, index).Result()
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	if rotates {
		count--
	}
	if count >= 16 {
		writeError(w, http.StatusTooManyRequests, "활성 로그인 세션이 너무 많습니다")
		return false
	}
	session := sharedSession{User: user, CLI: cli, Epoch: epoch, Expires: now.Add(sessionDuration)}
	raw, err := json.Marshal(session)
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	key := sessionKey(token)
	_, err = c.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		if ok && replaced.cli {
			p.Del(ctx, replaced.key)
			p.ZRem(ctx, "infra:user-sessions:"+replaced.user, replaced.key)
		}
		p.Set(ctx, key, raw, sessionDuration)
		p.ZAdd(ctx, index, redis.Z{Score: float64(session.Expires.Unix()), Member: key})
		p.Expire(ctx, index, sessionDuration)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
	}
	return err == nil
}

func (c *cluster) revokeToken(token string) error {
	session, _ := c.findSession(token)
	ctx, cancel := storageContext()
	defer cancel()
	key := sessionKey(token)
	_, err := c.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Del(ctx, key)
		p.ZRem(ctx, "infra:user-sessions:"+session.user, key)
		return nil
	})
	return err
}

func (c *cluster) revokeUser(user string) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Incr(ctx, epochKey(user))
		p.Del(ctx, "infra:user-sessions:"+user)
		return nil
	})
	return err
}

func (c *cluster) loginLocked(account string) (bool, error) {
	ctx, cancel := storageContext()
	defer cancel()
	locked, err := c.redis.Exists(ctx, "infra:login-lock:"+account).Result()
	return locked != 0, err
}

func (c *cluster) loginFailed(account string) error {
	ctx, cancel := storageContext()
	defer cancel()
	key := "infra:login-failures:" + account
	failures, err := c.redis.Incr(ctx, key).Result()
	if err != nil {
		return err
	}
	if failures < 5 {
		return c.redis.Expire(ctx, key, 10*time.Minute).Err()
	}
	_, err = c.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, "infra:login-lock:"+account, 1, 10*time.Second)
		p.Del(ctx, key)
		return nil
	})
	return err
}

func (c *cluster) loginSucceeded(account string) error {
	ctx, cancel := storageContext()
	defer cancel()
	return c.redis.Del(ctx, "infra:login-failures:"+account).Err()
}

type liveShell struct {
	session loginSession
	vmID    string
	cancel  context.CancelFunc
}

// watch keeps a connection under review by sweepShells until the returned function is called.
func (c *cluster) watch(id string, shell liveShell) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shells[id] = shell
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.shells, id)
	}
}

// sweepShells closes connections ended by an administrator, a logout, a password change, a lost grant or a deleted VM.
// Polling needs no delivery guarantee, so a revocation still takes effect after Redis or a gateway reconnects.
func (a *app) sweepShells() error {
	c := a.cluster
	c.mu.Lock()
	shells := make(map[string]liveShell, len(c.shells))
	ids := make([]string, 0, len(c.shells))
	for id, shell := range c.shells {
		shells[id] = shell
		ids = append(ids, id)
	}
	c.mu.Unlock()
	if len(shells) == 0 {
		return nil
	}
	ctx, cancel := storageContext()
	defer cancel()
	for id, shell := range shells {
		killed, err := c.redis.Exists(ctx, "infra:kill:"+id).Result()
		if err != nil {
			return err
		}
		epoch, err := c.epoch(ctx, shell.session.user)
		if err != nil {
			return err
		}
		present := int64(1)
		if !shell.session.cli { // An open CLI shell outlives its login token.
			if present, err = c.redis.Exists(ctx, shell.session.key).Result(); err != nil {
				return err
			}
		}
		if killed != 0 || epoch != shell.session.epoch || present == 0 {
			shell.cancel()
		}
	}
	if _, err := c.db.Exec(ctx, "UPDATE connections SET seen = now() WHERE id = ANY($1)", ids); err != nil {
		return err
	}
	vms, err := a.store.List()
	if err != nil {
		return err
	}
	for _, shell := range shells {
		allowed, err := a.permitted(shell.session, vms)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(allowed, hasID(shell.vmID)) {
			shell.cancel()
		}
	}
	return nil
}

const checksKey, checksLock = "infra:checks", "infra:checks:running"
const pendingCheck = `{"status":"pending"}`

// A result is dropped if the VM was edited while its check was running.
var finishCheck = redis.NewScript(`if redis.call('HGET', KEYS[1], ARGV[1]) == ARGV[2] then
	if ARGV[3] == '' then redis.call('HDEL', KEYS[1], ARGV[1]) else redis.call('HSET', KEYS[1], ARGV[1], ARGV[3]) end
end`)

func beginSharedChecks(db *redis.Client, ids []string) (bool, error) {
	ctx, cancel := storageContext()
	defer cancel()
	// The lock outlives the slowest possible run and frees itself if this gateway stops.
	free, err := db.SetNX(ctx, checksLock, 1, 30*time.Second+time.Duration(len(ids))*2*time.Second).Result()
	if err != nil || !free {
		return false, err
	}
	values := make([]any, 0, len(ids)*2)
	for _, id := range ids {
		values = append(values, id, pendingCheck)
	}
	return true, db.HSet(ctx, checksKey, values...).Err()
}

func sharedCheckResults(db *redis.Client) (map[string]vmCheck, error) {
	ctx, cancel := storageContext()
	defer cancel()
	running, err := db.Exists(ctx, checksLock).Result()
	if err != nil {
		return nil, err
	}
	saved, err := db.HGetAll(ctx, checksKey).Result()
	if err != nil {
		return nil, err
	}
	results := make(map[string]vmCheck, len(saved))
	for id, raw := range saved {
		var check vmCheck
		if err := json.Unmarshal([]byte(raw), &check); err != nil {
			return nil, err
		}
		if check.Status != "pending" || running != 0 {
			results[id] = check
		}
	}
	return results, nil
}

func finishSharedCheck(db *redis.Client, id string, check vmCheck) error {
	ctx, cancel := storageContext()
	defer cancel()
	value := ""
	if check.Status != "" {
		raw, err := json.Marshal(check)
		if err != nil {
			return err
		}
		value = string(raw)
	}
	err := finishCheck.Run(ctx, db, []string{checksKey}, id, pendingCheck, value).Err()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	return err
}
