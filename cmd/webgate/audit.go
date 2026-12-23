package main

import (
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

// auditEntry records one completed change. It never contains a password, key or note.
type auditEntry struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target"`
}

type auditLog struct {
	db      *cluster // nil when the log is kept in the local file
	mu      sync.Mutex
	path    string
	entries []auditEntry
}

func (l *auditLog) load(path string) error {
	l.path = path
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &l.entries)
}

func (l *auditLog) save(entry auditEntry) error {
	if l.db != nil {
		return l.db.insertAudit(entry)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
	l.entries = l.entries[max(0, len(l.entries)-1000):]
	if l.path == "" {
		return nil
	}
	data, err := json.Marshal(l.entries)
	if err != nil {
		return err
	}
	return infra.WriteAtomic(l.path, data, 0600)
}

// setupAdminName stands for the administrator created at setup. No account can register it.
const setupAdminName = "관리자"

func actorName(user string) string {
	if user == "" {
		return setupAdminName
	}
	return user
}

// record notes a change that has already been made, so a failure is logged instead of reported as a failed change.
func (a *app) record(actor, action, target string) {
	if err := a.audit.save(auditEntry{At: time.Now().UTC(), Actor: actorName(actor), Action: action, Target: target}); err != nil {
		log.Printf("작업 기록 저장 실패: %s %s: %v", action, target, err)
	}
}

func (a *app) listAudit(w http.ResponseWriter, _ *http.Request) {
	l := &a.audit
	if l.db != nil {
		entries, err := l.db.audits()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, entries)
		return
	}
	l.mu.Lock()
	entries := append([]auditEntry{}, l.entries...)
	l.mu.Unlock()
	slices.Reverse(entries)
	writeJSON(w, http.StatusOK, entries)
}

// vmAlias names a VM in the log. It falls back to the ID because the change itself must not depend on it.
func (a *app) vmAlias(id string) string {
	vms, err := a.store.List()
	if err != nil {
		return id
	}
	if index := slices.IndexFunc(vms, hasID(id)); index >= 0 {
		return vms[index].Alias
	}
	return id
}
