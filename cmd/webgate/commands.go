package main

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

// savedCommand is one line to put into a terminal. It belongs to User when Mine is set,
// otherwise to the members of Project, or to everyone when Project is empty.
type savedCommand struct {
	ID      string `json:"id"`
	Mine    bool   `json:"mine"`
	User    string `json:"user,omitempty"`
	Project string `json:"project"`
	Name    string `json:"name"`
	Command string `json:"command"`
}

const maxOwnCommands = 100

var errCommandNotFound = errors.New("저장된 명령을 찾을 수 없습니다")

func (c savedCommand) editableBy(session loginSession) bool {
	if c.Mine {
		return c.User == session.user
	}
	return session.account.manages(c.Project)
}

func (c savedCommand) label() string {
	return shortcut{Project: c.Project, Name: c.Name}.label()
}

func (d *projectData) commandIndex(id string, session loginSession) int {
	return slices.IndexFunc(d.Commands, func(c savedCommand) bool { return c.ID == id && c.editableBy(session) })
}

func (a *app) listCommands(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	data, err := a.projects.read()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	type commandView struct {
		savedCommand
		Manage bool `json:"manage"`
	}
	views := []commandView{}
	for _, item := range data.Commands {
		manage := item.editableBy(session)
		if manage || !item.Mine && (item.Project == "" || session.account.roleIn(item.Project) != "") {
			item.User = ""
			views = append(views, commandView{item, manage})
		}
	}
	slices.SortFunc(views, func(a, b commandView) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	writeJSON(w, http.StatusOK, views)
}

func (a *app) saveCommand(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var input struct {
		Mine                   bool
		Project, Name, Command string
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	next := savedCommand{ID: r.PathValue("id"), Mine: input.Mine, Project: input.Project,
		Name: strings.TrimSpace(input.Name), Command: strings.TrimSpace(input.Command)}
	if !safeText(next.Name, 48) || !safeText(next.Command, 500) {
		writeError(w, http.StatusBadRequest, "이름은 1~48자, 명령은 한 줄 500자 이내로 입력하세요")
		return
	}
	exists, err := true, error(nil)
	if next.Mine {
		next.User, next.Project = session.user, ""
	} else if next.Project != "" {
		exists, err = a.projectExists(next.Project)
	}
	if err == nil && (!exists || !next.editableBy(session)) {
		err = errProjectNotFound
	}
	created := next.ID == ""
	if err == nil && created {
		next.ID, err = infra.RandomToken(16)
	}
	if err == nil {
		err = a.projects.update(func(data *projectData) error {
			if !created {
				index := data.commandIndex(next.ID, session)
				if index < 0 {
					return errCommandNotFound
				}
				data.Commands[index] = next
				return nil
			}
			own := 0
			for _, item := range data.Commands {
				if item.Mine && item.User == session.user {
					own++
				}
			}
			if next.Mine && own >= maxOwnCommands {
				return &statusError{http.StatusConflict, "내 명령은 100개까지 저장할 수 있습니다"}
			}
			data.Commands = append(data.Commands, next)
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !next.Mine { // Personal commands concern nobody else.
		a.record(session.user, "공용 명령 저장", next.label())
	}
	next.User = ""
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, next)
}

func (a *app) deleteCommand(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var removed savedCommand
	err := a.projects.update(func(data *projectData) error {
		index := data.commandIndex(r.PathValue("id"), session)
		if index < 0 {
			return errCommandNotFound
		}
		removed = data.Commands[index]
		data.Commands = slices.Delete(data.Commands, index, index+1)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !removed.Mine {
		a.record(session.user, "공용 명령 삭제", removed.label())
	}
	w.WriteHeader(http.StatusNoContent)
}
