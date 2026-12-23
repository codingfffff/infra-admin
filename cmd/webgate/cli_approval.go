package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/redis/go-redis/v9"
)

const approvalDuration = 10 * time.Minute

// cliRequest is a CLI waiting for a signed-in browser to approve it.
// The CLI alone holds the secret; the browser only ever sees the short code.
type cliRequest struct {
	Code    string
	Device  string
	Status  string // pending, approved or denied
	User    string
	Epoch   int64
	Expires time.Time
}

type cliDevice struct {
	ID      string    `json:"id"`
	Device  string    `json:"device"`
	Expires time.Time `json:"expires"`
}

// Letters and digits that are not mistaken for each other or form words.
const codeLetters = "BCDFGHJKLMNPQRSTVWXZ23456789"

func newApprovalCode() string {
	raw := make([]byte, 8)
	for i := range raw {
		for {
			var b [1]byte
			_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
			if int(b[0]) < 256-256%len(codeLetters) {
				raw[i] = codeLetters[int(b[0])%len(codeLetters)]
				break
			}
		}
	}
	return string(raw[:4]) + "-" + string(raw[4:])
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func deviceName(value string) string {
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, value))
	if runes := []rune(value); len(runes) > 60 {
		value = string(runes[:60])
	}
	if value == "" {
		return "이름 없는 기기"
	}
	return value
}

func approvalKey(id string) string       { return "infra:cli-request:" + id }
func approvalCodeKey(code string) string { return "infra:cli-code:" + code }

var errTooManyRequests = errors.New("CLI 로그인 요청이 너무 많습니다. 잠시 후 다시 시도하세요")

func (a *app) addApproval(id string, request cliRequest) error {
	if a.cluster != nil {
		ctx, cancel := storageContext()
		defer cancel()
		raw, err := json.Marshal(request)
		if err != nil {
			return err
		}
		_, err = a.cluster.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Set(ctx, approvalKey(id), raw, approvalDuration)
			p.Set(ctx, approvalCodeKey(request.Code), id, approvalDuration)
			return nil
		})
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, old := range a.approvals {
		if time.Now().After(old.Expires) {
			delete(a.approvals, key)
		}
	}
	if len(a.approvals) >= 256 {
		return errTooManyRequests
	}
	if a.approvals == nil {
		a.approvals = make(map[string]cliRequest)
	}
	a.approvals[id] = request
	return nil
}

// approvalByCode returns an empty ID when the code is unknown or has expired.
func (a *app) approvalByCode(code string) (string, cliRequest, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if a.cluster != nil {
		ctx, cancel := storageContext()
		defer cancel()
		id, err := a.cluster.redis.Get(ctx, approvalCodeKey(code)).Result()
		if errors.Is(err, redis.Nil) {
			return "", cliRequest{}, nil
		}
		if err != nil {
			return "", cliRequest{}, err
		}
		request, err := a.approval(id)
		if err != nil || request.Code == "" {
			return "", cliRequest{}, err
		}
		return id, request, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, request := range a.approvals {
		if request.Code == code && time.Now().Before(request.Expires) {
			return id, request, nil
		}
	}
	return "", cliRequest{}, nil
}

// approval returns an empty request when it is unknown or has expired.
func (a *app) approval(id string) (cliRequest, error) {
	var request cliRequest
	if a.cluster != nil {
		ctx, cancel := storageContext()
		defer cancel()
		raw, err := a.cluster.redis.Get(ctx, approvalKey(id)).Bytes()
		if errors.Is(err, redis.Nil) {
			return request, nil
		}
		if err == nil {
			err = json.Unmarshal(raw, &request)
		}
		return request, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if saved := a.approvals[id]; time.Now().Before(saved.Expires) {
		request = saved
	}
	return request, nil
}

// answerApproval records the browser's decision. Each code can be answered once.
func (a *app) answerApproval(id string, request cliRequest) (bool, error) {
	if a.cluster != nil {
		ctx, cancel := storageContext()
		defer cancel()
		raw, err := json.Marshal(request)
		if err != nil {
			return false, err
		}
		removed, err := a.cluster.redis.Del(ctx, approvalCodeKey(request.Code)).Result()
		if err != nil || removed == 0 {
			return false, err
		}
		return a.cluster.redis.SetXX(ctx, approvalKey(id), raw, redis.KeepTTL).Result()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.approvals[id].Status != "pending" {
		return false, nil
	}
	a.approvals[id] = request
	return true, nil
}

// takeApproval removes an answered request, so an approval yields one login.
func (a *app) takeApproval(id string) (bool, error) {
	if a.cluster != nil {
		ctx, cancel := storageContext()
		defer cancel()
		removed, err := a.cluster.redis.Del(ctx, approvalKey(id)).Result()
		return removed != 0, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.approvals[id]
	delete(a.approvals, id)
	return ok, nil
}

func fromBrowser(r *http.Request) bool {
	return r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != ""
}

func (a *app) requestCLIApproval(w http.ResponseWriter, r *http.Request) {
	if fromBrowser(r) {
		writeError(w, http.StatusForbidden, "CLI에서 로그인하세요")
		return
	}
	var input struct{ Device string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	secret, err := infra.RandomToken(32)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	request := cliRequest{Code: newApprovalCode(), Device: deviceName(input.Device), Status: "pending", Expires: time.Now().Add(approvalDuration)}
	if err := a.addApproval(hashToken(secret), request); errors.Is(err, errTooManyRequests) {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	} else if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret, "code": request.Code, "expiresIn": int(approvalDuration.Seconds())})
}

func (a *app) showCLIApproval(w http.ResponseWriter, r *http.Request) {
	_, request, err := a.approvalByCode(r.PathValue("code"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if request.Status != "pending" {
		writeError(w, http.StatusNotFound, "코드를 찾을 수 없습니다. 만료되었거나 이미 사용한 코드입니다")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"code": request.Code, "device": request.Device})
}

func (a *app) answerCLIApproval(w http.ResponseWriter, r *http.Request) {
	var input struct{ Allow bool }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, request, err := a.approvalByCode(r.PathValue("code"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	session := requestPrincipal(r)
	request.User, request.Epoch, request.Status = session.user, session.epoch, "denied"
	if input.Allow {
		request.Status = "approved"
	}
	answered := false
	if id != "" {
		if answered, err = a.answerApproval(id, request); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	if !answered {
		writeError(w, http.StatusNotFound, "코드를 찾을 수 없습니다. 만료되었거나 이미 사용한 코드입니다")
		return
	}
	if input.Allow {
		a.record(session.user, "CLI 기기 연결", request.Device)
	}
	w.WriteHeader(http.StatusNoContent)
}

// finishCLIApproval is polled by the CLI and hands over a login once the browser has approved it.
func (a *app) finishCLIApproval(w http.ResponseWriter, r *http.Request) {
	if fromBrowser(r) {
		writeError(w, http.StatusForbidden, "CLI에서 로그인하세요")
		return
	}
	var input struct{ Secret string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id := hashToken(input.Secret)
	request, err := a.approval(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if request.Status == "pending" {
		writeJSON(w, http.StatusAccepted, map[string]string{})
		return
	}
	taken := false
	if request.Status != "" {
		if taken, err = a.takeApproval(id); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	switch {
	case !taken:
		writeError(w, http.StatusGone, "로그인 요청이 만료되었습니다. 다시 실행하세요")
	case request.Status != "approved":
		writeError(w, http.StatusForbidden, "브라우저에서 로그인을 거절했습니다")
	default:
		if token, ok := a.newSession(w, true, request.User, bearer(r), request.Epoch, request.Device); ok {
			writeJSON(w, http.StatusOK, map[string]string{"token": token, "role": a.cliRole(request.User)})
		}
	}
}

func (a *app) cliLogout(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.cliSession(r); ok {
		if err := a.revoke(bearer(r)); err != nil {
			writeStoreError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{})
}

func (a *app) listCLIDevices(w http.ResponseWriter, r *http.Request) {
	user := requestPrincipal(r).user
	devices := []cliDevice{}
	if a.cluster != nil {
		var err error
		if devices, err = a.cluster.cliDevices(user); err != nil {
			writeStoreError(w, err)
			return
		}
	} else {
		a.mu.Lock()
		for token, session := range a.sessions {
			if session.cli && session.user == user && session.valid() {
				devices = append(devices, cliDevice{hashToken(token), session.device, session.expires})
			}
		}
		a.mu.Unlock()
	}
	slices.SortFunc(devices, func(x, y cliDevice) int { return y.Expires.Compare(x.Expires) })
	writeJSON(w, http.StatusOK, devices)
}

func (a *app) removeCLIDevice(w http.ResponseWriter, r *http.Request) {
	user, id := requestPrincipal(r).user, r.PathValue("id")
	device := ""
	if a.cluster != nil {
		devices, err := a.cluster.cliDevices(user)
		if err == nil {
			if index := slices.IndexFunc(devices, func(d cliDevice) bool { return d.ID == id }); index >= 0 {
				device = devices[index].Device
				err = a.cluster.dropSession(user, sessionPrefix+id)
			}
		}
		if err != nil {
			writeStoreError(w, err)
			return
		}
	} else {
		a.mu.Lock()
		for token, session := range a.sessions {
			if session.cli && session.user == user && hashToken(token) == id {
				device = session.device
				session.cancel()
				delete(a.sessions, token)
			}
		}
		a.mu.Unlock()
	}
	if device == "" {
		writeError(w, http.StatusNotFound, "이미 연결이 해제된 기기입니다")
		return
	}
	a.record(user, "CLI 기기 해제", device)
	w.WriteHeader(http.StatusNoContent)
}

func (c *cluster) cliDevices(user string) ([]cliDevice, error) {
	ctx, cancel := storageContext()
	defer cancel()
	epoch, err := c.epoch(ctx, user)
	if err != nil {
		return nil, err
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	keys, err := c.redis.ZRangeByScore(ctx, "infra:user-sessions:"+user, &redis.ZRangeBy{Min: now, Max: "+inf"}).Result()
	devices := []cliDevice{}
	if err != nil || len(keys) == 0 {
		return devices, err
	}
	values, err := c.redis.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		raw, ok := value.(string)
		if !ok {
			continue
		}
		var session sharedSession
		if err := json.Unmarshal([]byte(raw), &session); err != nil {
			log.Printf("세션 읽기 실패: %v", err)
			continue
		}
		if session.CLI && session.Epoch == epoch {
			devices = append(devices, cliDevice{strings.TrimPrefix(keys[i], sessionPrefix), session.Device, session.Expires})
		}
	}
	return devices, nil
}

func (c *cluster) dropSession(user, key string) error {
	ctx, cancel := storageContext()
	defer cancel()
	_, err := c.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Del(ctx, key)
		p.ZRem(ctx, "infra:user-sessions:"+user, key)
		return nil
	})
	return err
}
