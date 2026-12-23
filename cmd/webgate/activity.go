package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

type connectionEvent struct {
	ID      string
	VMID    string
	VM      string
	User    string
	Channel string
	Status  string
	Started time.Time
	Ended   *time.Time
}
type activityLog struct {
	db     *cluster // nil when history is kept in the local file
	mu     sync.Mutex
	path   string
	recent []connectionEvent
	live   map[string]context.CancelFunc
}

func (l *activityLog) load(path string) error {
	l.path = path
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &l.recent); err != nil {
		return err
	}
	for i := range l.recent {
		if l.recent[i].Ended == nil {
			l.recent[i].Status = "서버 재시작"
		}
	}
	return nil
}
func (l *activityLog) persist() {
	if l.path == "" {
		return
	}
	data, err := json.Marshal(l.recent)
	if err == nil {
		err = infra.WriteAtomic(l.path, data, 0600)
	}
	if err != nil {
		log.Printf("접속 이력 저장 실패: %v", err)
	}
}
func (l *activityLog) start(vmID, vm, user, channel string, cancel context.CancelFunc) (string, error) {
	id, err := infra.RandomToken(16)
	if err != nil {
		return "", err
	}
	user = actorName(user)
	event := connectionEvent{ID: id, VMID: vmID, VM: vm, User: user, Channel: channel, Status: "연결 중", Started: time.Now().UTC()}
	if l.db != nil {
		if err := l.db.insertConnection(event); err != nil {
			return "", err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live == nil {
		l.live = make(map[string]context.CancelFunc)
	}
	if l.db != nil {
		l.live[id] = cancel
		return id, nil
	}
	for i := 0; len(l.recent) >= 1000 && i < len(l.recent); i++ {
		if l.live[l.recent[i].ID] == nil {
			l.recent = slices.Delete(l.recent, i, i+1)
			break
		}
	}
	l.live[id] = cancel
	l.recent = append(l.recent, event)
	l.persist()
	return id, nil
}
func (l *activityLog) update(id, status string, finished bool) {
	if l.db != nil {
		if err := l.db.updateConnection(id, status, finished); err != nil {
			log.Printf("접속 이력 저장 실패: %v", err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if finished {
		delete(l.live, id)
	}
	for i := range l.recent {
		if l.recent[i].ID == id {
			if finished {
				now := time.Now().UTC()
				l.recent[i].Ended = &now
			}
			if l.recent[i].Status != "관리자 종료" {
				l.recent[i].Status = status
			}
			l.persist()
			return
		}
	}
}
func (a *app) listActivity(w http.ResponseWriter, r *http.Request) {
	l := &a.activity
	if l.db != nil {
		items, err := l.db.connections()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, 200, items)
		return
	}
	l.mu.Lock()
	items := append([]connectionEvent{}, l.recent...)
	l.mu.Unlock()
	slices.Reverse(items)
	writeJSON(w, 200, items)
}
func (a *app) endActivity(w http.ResponseWriter, r *http.Request) {
	l := &a.activity
	id := r.PathValue("id")
	if l.db != nil {
		switch found, err := l.db.endConnection(id); {
		case err != nil:
			writeStoreError(w, err)
		case !found:
			writeError(w, 404, "종료된 세션입니다")
		default:
			w.WriteHeader(204)
		}
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cancel := l.live[id]
	if cancel == nil {
		writeError(w, 404, "종료된 세션입니다")
		return
	}
	for i := range l.recent {
		if l.recent[i].ID == id {
			l.recent[i].Status = "관리자 종료"
			break
		}
	}
	cancel()
	w.WriteHeader(204)
}

// closeUnavailable ends this server's connections to a VM that was deleted or whose user lost access.
// An empty vmID reviews every connection. In a cluster sweepShells does the same work.
func (a *app) closeUnavailable(vmID string, deleted bool) {
	l := &a.activity
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, event := range l.recent {
		if cancel := l.live[event.ID]; cancel != nil && (vmID == "" || event.VMID == vmID) && (deleted || event.User != setupAdminName && !a.mayConnect(loginSession{user: event.User}, event.VMID)) {
			cancel()
		}
	}
}

// closeAll ends every open connection and waits briefly for their history to be saved.
func (l *activityLog) closeAll() {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		l.mu.Lock()
		for _, cancel := range l.live {
			cancel()
		}
		open := len(l.live)
		l.mu.Unlock()
		if open == 0 {
			return
		}
	}
}
