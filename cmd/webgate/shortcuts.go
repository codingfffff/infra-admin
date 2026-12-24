package main

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

// shortcut links to a web service. An empty Project shows it to everyone.
type shortcut struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

var errShortcutNotFound = errors.New("바로가기를 찾을 수 없습니다")

func (d *projectData) shortcutIndex(id string) int {
	return slices.IndexFunc(d.Shortcuts, func(s shortcut) bool { return s.ID == id })
}

// webAddress accepts only plain web links, because browsers run other schemes such as javascript:.
func webAddress(value string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
		return "", false
	}
	address := parsed.String()
	return address, len(address) <= 2000
}

func (a *app) listShortcuts(w http.ResponseWriter, r *http.Request) {
	account := requestPrincipal(r).account
	data, err := a.projects.read()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	type shortcutView struct {
		shortcut
		Manage bool `json:"manage"`
	}
	views := []shortcutView{}
	for _, item := range data.Shortcuts {
		if item.Project == "" || account.Admin || account.roleIn(item.Project) != "" {
			views = append(views, shortcutView{item, account.manages(item.Project)})
		}
	}
	slices.SortFunc(views, func(a, b shortcutView) int {
		return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	writeJSON(w, http.StatusOK, views)
}

func (a *app) saveShortcut(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var input struct{ Project, Name, URL, Description string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	next := shortcut{ID: r.PathValue("id"), Project: input.Project, Name: strings.TrimSpace(input.Name), Description: strings.TrimSpace(input.Description)}
	address, ok := webAddress(input.URL)
	if !ok {
		writeError(w, http.StatusBadRequest, "http:// 또는 https://로 시작하는 주소를 입력하세요. 주소에 계정 정보는 넣을 수 없습니다")
		return
	}
	next.URL = address
	if !safeText(next.Name, 48) || next.Description != "" && !safeText(next.Description, 100) {
		writeError(w, http.StatusBadRequest, "이름은 1~48자, 설명은 100자 이내로 입력하세요")
		return
	}
	exists, err := true, error(nil)
	if next.Project != "" {
		exists, err = a.projectExists(next.Project)
	}
	if err == nil && (!exists || !session.account.manages(next.Project)) {
		err = errProjectNotFound
	}
	status, action := http.StatusOK, "바로가기 수정"
	if err == nil && next.ID == "" {
		status, action = http.StatusCreated, "바로가기 등록"
		next.ID, err = infra.RandomToken(16)
	}
	if err == nil {
		err = a.projects.update(func(data *projectData) error {
			if status == http.StatusCreated {
				data.Shortcuts = append(data.Shortcuts, next)
				return nil
			}
			index := data.shortcutIndex(next.ID)
			if index < 0 || !session.account.manages(data.Shortcuts[index].Project) {
				return errShortcutNotFound
			}
			data.Shortcuts[index] = next
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(session.user, action, next.label())
	writeJSON(w, status, next)
}

func (a *app) deleteShortcut(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var removed shortcut
	err := a.projects.update(func(data *projectData) error {
		index := data.shortcutIndex(r.PathValue("id"))
		if index < 0 || !session.account.manages(data.Shortcuts[index].Project) {
			return errShortcutNotFound
		}
		removed = data.Shortcuts[index]
		data.Shortcuts = slices.Delete(data.Shortcuts, index, index+1)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(session.user, "바로가기 삭제", removed.label())
	w.WriteHeader(http.StatusNoContent)
}

func (s shortcut) label() string {
	if s.Project == "" {
		return "모든 사용자: " + s.Name
	}
	return s.Project + ": " + s.Name
}
