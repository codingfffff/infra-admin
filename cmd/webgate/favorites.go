package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

// serverUse is what one account did with one VM.
type serverUse struct {
	ID        string     `json:"id"`
	Favorite  bool       `json:"favorite"`
	Connected *time.Time `json:"connected,omitempty"` // the last successful connection
}

// useStore keeps favourites and recent connections by account. The administrator created at setup has an empty name.
type useStore struct {
	db   *cluster // nil when they are kept in the local file
	mu   sync.RWMutex
	path string
	data map[string][]serverUse
}

func (s *useStore) load(path string) error {
	s.path = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &s.data)
}

func (s *useStore) list(user string) ([]serverUse, error) {
	if s.db != nil {
		return s.db.serverUses(user)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.data[user]), nil
}

func (s *useStore) setFavorite(user, vmID string, favorite bool) error {
	if s.db != nil {
		return s.db.setFavorite(user, vmID, favorite)
	}
	return s.change(user, vmID, func(use *serverUse) { use.Favorite = favorite })
}

func (s *useStore) markConnected(user, vmID string) error {
	if s.db != nil {
		return s.db.markConnected(user, vmID, time.Now())
	}
	now := time.Now().UTC()
	return s.change(user, vmID, func(use *serverUse) { use.Connected = &now })
}

func (s *useStore) change(user, vmID string, change func(*serverUse)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	uses := slices.Clone(s.data[user])
	index := slices.IndexFunc(uses, func(use serverUse) bool { return use.ID == vmID })
	if index < 0 {
		index = len(uses)
		uses = append(uses, serverUse{ID: vmID})
	}
	change(&uses[index])
	next := maps.Clone(s.data)
	if next == nil {
		next = make(map[string][]serverUse)
	}
	next[user] = uses
	return s.writeLocked(next)
}

func (s *useStore) forgetUser(user string) error {
	if s.db != nil {
		return s.db.forgetUses(user)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[user]; !ok {
		return nil
	}
	next := maps.Clone(s.data)
	delete(next, user)
	return s.writeLocked(next)
}

// forgetVM is only needed for the local file. The database removes the rows together with the VM.
func (s *useStore) forgetVM(vmID string) error {
	if s.db != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, changed := make(map[string][]serverUse), false
	for user, uses := range s.data {
		next[user] = slices.DeleteFunc(slices.Clone(uses), func(use serverUse) bool { return use.ID == vmID })
		changed = changed || len(next[user]) != len(uses)
	}
	if !changed {
		return nil
	}
	return s.writeLocked(next)
}

func (s *useStore) writeLocked(next map[string][]serverUse) error {
	if s.path != "" {
		raw, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		if err := infra.WriteAtomic(s.path, append(raw, '\n'), 0600); err != nil {
			return err
		}
	}
	s.data = next
	return nil
}

// listUses leaves out VMs that the account can no longer open. They come back with the access.
func (a *app) listUses(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	vms, err := a.visibleVMs(session)
	var uses []serverUse
	if err == nil {
		uses, err = a.uses.list(session.user)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	visible := []serverUse{}
	for _, use := range uses {
		if slices.ContainsFunc(vms, hasID(use.ID)) {
			visible = append(visible, use)
		}
	}
	writeJSON(w, http.StatusOK, visible)
}

func (a *app) saveFavorite(w http.ResponseWriter, r *http.Request) {
	session, id := requestPrincipal(r), r.PathValue("id")
	vms, err := a.visibleVMs(session)
	if err == nil && !slices.ContainsFunc(vms, hasID(id)) {
		err = infra.ErrNotFound
	}
	if err == nil {
		err = a.uses.setFavorite(session.user, id, r.Method == http.MethodPut)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
