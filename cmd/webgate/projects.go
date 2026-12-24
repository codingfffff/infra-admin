package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

const (
	roleManager    = "manager" // edits the project's VMs and decides who joins
	roleMember     = "member"  // connects to the project's VMs
	defaultProject = infra.DefaultProject
	maxGrantDays   = 365
	keptRequests   = 500 // answered requests kept for reference
)

// membership is stored with the account. A nil Expires means no end date.
type membership struct {
	Project string     `json:"project"`
	Role    string     `json:"role"`
	Expires *time.Time `json:"expires,omitempty"`
}

func (m membership) active() bool { return m.Expires == nil || time.Now().Before(*m.Expires) }

// project settings are optional. A project also exists when a VM names it.
type project struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Accepting   bool   `json:"accepting"` // listed for everyone, who may then ask to join
}

type joinRequest struct {
	ID        string     `json:"id"`
	Username  string     `json:"username"`
	Project   string     `json:"project"`
	Reason    string     `json:"reason"`
	Days      int        `json:"days"` // 0 asks for access without an end date
	Status    string     `json:"status"`
	Created   time.Time  `json:"created"`
	DecidedBy string     `json:"decidedBy,omitempty"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
}

type projectData struct {
	Projects  []project      `json:"projects"`
	Requests  []joinRequest  `json:"requests"`
	Shortcuts []shortcut     `json:"shortcuts"`
	Commands  []savedCommand `json:"commands"`
}

type projectStore struct {
	db   *cluster // nil when projects are kept in the local file
	mu   sync.RWMutex
	path string
	data projectData
}

var (
	errProjectNotFound = errors.New("프로젝트를 찾을 수 없습니다")
	errProjectConflict = errors.New("이미 사용 중인 프로젝트 이름입니다")
	errRequestNotFound = errors.New("이미 처리되었거나 취소된 신청입니다")
	errRequestConflict = errors.New("이미 신청한 프로젝트입니다")
)

func (s *projectStore) load(path string) error {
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

func (s *projectStore) read() (projectData, error) {
	if s.db != nil {
		return s.db.projectData()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data, nil
}

func (s *projectStore) update(change func(*projectData) error) error {
	if s.db != nil {
		return s.db.updateProjects(change)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := projectData{Projects: slices.Clone(s.data.Projects), Requests: slices.Clone(s.data.Requests), Shortcuts: slices.Clone(s.data.Shortcuts),
		Commands: slices.Clone(s.data.Commands)}
	if err := change(&next); err != nil {
		return err
	}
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

func (d *projectData) index(name string) int {
	return slices.IndexFunc(d.Projects, func(p project) bool { return p.Name == name })
}

// safeText accepts one line of visible text.
func safeText(value string, limit int) bool {
	return value != "" && utf8.RuneCountInString(value) <= limit &&
		strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
		}) == -1
}

func grantExpiry(days int) *time.Time {
	if days == 0 {
		return nil
	}
	expires := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
	return &expires
}

func validDays(days int) bool { return days >= 0 && days <= maxGrantDays }

// roleIn reports the account's current role in a project, or nothing once its access has ended.
func (u userProfile) roleIn(name string) string {
	for _, m := range u.Memberships {
		if m.Project == name && m.active() {
			return m.Role
		}
	}
	return ""
}

func (u userProfile) manages(name string) bool {
	return u.Admin || u.roleIn(name) == roleManager
}

func setMembership(list []membership, next membership) []membership {
	list = slices.Clone(list)
	if index := slices.IndexFunc(list, func(m membership) bool { return m.Project == next.Project }); index >= 0 {
		list[index] = next
		return list
	}
	return append(list, next)
}

func dropMembership(list []membership, name string) []membership {
	return slices.DeleteFunc(slices.Clone(list), func(m membership) bool { return m.Project == name })
}

type projectView struct {
	project
	Manage  bool       `json:"manage"`
	Role    string     `json:"role,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
	VMs     int        `json:"vms"`
	Members int        `json:"members"`
}

// allProjects joins saved settings with the projects that VMs name.
func (a *app) allProjects() ([]projectView, error) {
	data, err := a.projects.read()
	if err != nil {
		return nil, err
	}
	vms, err := a.store.List()
	if err != nil {
		return nil, err
	}
	views := make([]projectView, 0, len(data.Projects))
	for _, saved := range data.Projects {
		views = append(views, projectView{project: saved})
	}
	for _, vm := range vms {
		name := workspaceName(vm)
		index := slices.IndexFunc(views, func(v projectView) bool { return v.Name == name })
		if index < 0 {
			index = len(views)
			views = append(views, projectView{project: project{Name: name}})
		}
		views[index].VMs++
	}
	slices.SortFunc(views, func(a, b projectView) int { return strings.Compare(a.Name, b.Name) })
	return views, nil
}

func (a *app) projectExists(name string) (bool, error) {
	views, err := a.allProjects()
	return slices.ContainsFunc(views, func(v projectView) bool { return v.Name == name }), err
}

// listProjects shows outsiders only the name and description of projects that accept requests.
func (a *app) listProjects(w http.ResponseWriter, r *http.Request) {
	account := requestPrincipal(r).account
	all, err := a.allProjects()
	var users []userProfile
	if err == nil {
		users, err = a.users.list()
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	views := make([]projectView, 0, len(all))
	for _, view := range all {
		index := slices.IndexFunc(account.Memberships, func(m membership) bool { return m.Project == view.Name })
		if index >= 0 {
			view.Expires = account.Memberships[index].Expires
		}
		view.Role, view.Manage = account.roleIn(view.Name), account.manages(view.Name)
		if view.Role == "" && !view.Manage {
			if !view.Accepting && index < 0 {
				continue
			}
			view.VMs = 0
		}
		if view.Manage {
			for _, user := range users {
				if slices.ContainsFunc(user.Memberships, func(m membership) bool { return m.Project == view.Name }) {
					view.Members++
				}
			}
		}
		views = append(views, view)
	}
	writeJSON(w, http.StatusOK, views)
}

type projectInput struct {
	Name, Description string
	Accepting         bool
}

func readProject(w http.ResponseWriter, r *http.Request) (project, bool) {
	var input projectInput
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return project{}, false
	}
	next := project{Name: strings.TrimSpace(input.Name), Description: strings.TrimSpace(input.Description), Accepting: input.Accepting}
	if !safeText(next.Name, 48) || next.Name == "." || next.Name == ".." || next.Description != "" && !safeText(next.Description, 300) {
		writeError(w, http.StatusBadRequest, "프로젝트 이름은 1~48자, 소개는 300자 이내로 입력하세요")
		return project{}, false
	}
	return next, true
}

func (a *app) createProject(w http.ResponseWriter, r *http.Request) {
	next, ok := readProject(w, r)
	if !ok {
		return
	}
	exists, err := a.projectExists(next.Name)
	if err == nil && exists {
		err = errProjectConflict
	}
	if err == nil {
		err = a.projects.update(func(data *projectData) error {
			if data.index(next.Name) >= 0 {
				return errProjectConflict
			}
			data.Projects = append(data.Projects, next)
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(requestPrincipal(r).user, "프로젝트 생성", next.Name)
	writeJSON(w, http.StatusCreated, next)
}

// managedProject finds the project in the path. Outsiders cannot tell a hidden project from a missing one.
func (a *app) managedProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	exists, err := a.projectExists(name)
	if err != nil {
		writeStoreError(w, err)
		return "", false
	}
	if !exists || !requestPrincipal(r).account.manages(name) {
		writeStoreError(w, errProjectNotFound)
		return "", false
	}
	return name, true
}

func (a *app) updateProject(w http.ResponseWriter, r *http.Request) {
	previous, ok := a.managedProject(w, r)
	if !ok {
		return
	}
	next, ok := readProject(w, r)
	if !ok {
		return
	}
	session := requestPrincipal(r)
	if next.Name != previous {
		if !session.account.Admin {
			writeError(w, http.StatusForbidden, "프로젝트 이름은 시스템 관리자가 바꿀 수 있습니다")
			return
		}
		if err := a.renameProject(previous, next.Name); err != nil {
			writeStoreError(w, err)
			return
		}
		a.record(session.user, "프로젝트 이름 변경", previous+" → "+next.Name)
	}
	err := a.projects.update(func(data *projectData) error {
		if index := data.index(next.Name); index >= 0 {
			data.Projects[index] = next
		} else {
			data.Projects = append(data.Projects, next)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(session.user, "프로젝트 설정 변경", next.Name)
	writeJSON(w, http.StatusOK, next)
}

// changeMemberships applies a change to every account that belongs to the project.
func (a *app) changeMemberships(name string, change func([]membership) []membership) error {
	users, err := a.users.list()
	if err != nil {
		return err
	}
	for _, user := range users {
		if !slices.ContainsFunc(user.Memberships, func(m membership) bool { return m.Project == name }) {
			continue
		}
		err := a.users.change(user.Username, func(u *registeredUser) { u.Memberships = change(u.Memberships) })
		if err != nil && !errors.Is(err, errUserNotFound) {
			return err
		}
	}
	return nil
}

// renameProject gives members both names while the VMs move, so no open terminal loses its access on the way.
func (a *app) renameProject(previous, name string) error {
	exists, err := a.projectExists(name)
	if err != nil {
		return err
	}
	if exists {
		return errProjectConflict
	}
	err = a.changeMemberships(previous, func(list []membership) []membership {
		if index := slices.IndexFunc(list, func(m membership) bool { return m.Project == previous }); index >= 0 {
			moved := list[index]
			moved.Project = name
			return setMembership(list, moved)
		}
		return list
	})
	if err == nil {
		err = a.store.MoveWorkspace(func(vm infra.VM) bool { return workspaceName(vm) == previous }, name)
	}
	if err != nil {
		return errors.Join(err, a.changeMemberships(name, func(list []membership) []membership { return dropMembership(list, name) }))
	}
	err = a.projects.update(func(data *projectData) error {
		if index := data.index(previous); index >= 0 {
			data.Projects[index].Name = name
		}
		for index := range data.Requests {
			if data.Requests[index].Project == previous {
				data.Requests[index].Project = name
			}
		}
		for index := range data.Shortcuts {
			if data.Shortcuts[index].Project == previous {
				data.Shortcuts[index].Project = name
			}
		}
		for index := range data.Commands {
			if data.Commands[index].Project == previous {
				data.Commands[index].Project = name
			}
		}
		return nil
	})
	if err == nil {
		err = a.alerts.update(func(data *alertData) error {
			for index := range data.Channels {
				if data.Channels[index].Project == previous {
					data.Channels[index].Project = name
				}
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	return a.changeMemberships(previous, func(list []membership) []membership { return dropMembership(list, previous) })
}

func (a *app) deleteProject(w http.ResponseWriter, r *http.Request) {
	name, ok := a.managedProject(w, r)
	if !ok {
		return
	}
	vms, err := a.store.List()
	if err == nil && slices.ContainsFunc(vms, func(vm infra.VM) bool { return workspaceName(vm) == name }) {
		writeError(w, http.StatusConflict, "서버가 있는 프로젝트는 삭제할 수 없습니다. 서버를 먼저 다른 프로젝트로 옮기세요")
		return
	}
	if err == nil {
		err = a.changeMemberships(name, func(list []membership) []membership { return dropMembership(list, name) })
	}
	if err == nil {
		err = a.projects.update(func(data *projectData) error {
			data.Projects = slices.DeleteFunc(data.Projects, func(p project) bool { return p.Name == name })
			data.Requests = slices.DeleteFunc(data.Requests, func(q joinRequest) bool { return q.Project == name && q.Status == "pending" })
			data.Shortcuts = slices.DeleteFunc(data.Shortcuts, func(s shortcut) bool { return s.Project == name })
			data.Commands = slices.DeleteFunc(data.Commands, func(c savedCommand) bool { return c.Project == name })
			return nil
		})
	}
	if err == nil {
		err = a.alerts.update(func(data *alertData) error {
			data.Channels = slices.DeleteFunc(data.Channels, func(c alertChannel) bool { return c.Project == name })
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(requestPrincipal(r).user, "프로젝트 삭제", name)
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) listMembers(w http.ResponseWriter, r *http.Request) {
	name, ok := a.managedProject(w, r)
	if !ok {
		return
	}
	users, err := a.users.list()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	type member struct {
		membership
		Username     string `json:"username"`
		Name         string `json:"name"`
		Organization string `json:"organization"`
		Active       bool   `json:"active"`
	}
	members := []member{}
	for _, user := range users {
		for _, m := range user.Memberships {
			if m.Project == name {
				members = append(members, member{m, user.Username, user.Name, user.Organization, m.active() && !user.Disabled})
			}
		}
	}
	writeJSON(w, http.StatusOK, members)
}

// saveMember adds an account or changes its role. Without days an existing end date stays as it is.
func (a *app) saveMember(w http.ResponseWriter, r *http.Request) {
	name, ok := a.managedProject(w, r)
	if !ok {
		return
	}
	var input struct {
		Role string
		Days *int
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if input.Role != roleManager && input.Role != roleMember || input.Days != nil && !validDays(*input.Days) {
		writeError(w, http.StatusBadRequest, "역할과 기간(최대 365일)을 확인하세요")
		return
	}
	username := strings.ToLower(r.PathValue("username"))
	err := a.users.change(username, func(user *registeredUser) {
		next := membership{Project: name, Role: input.Role}
		if input.Days != nil {
			next.Expires = grantExpiry(*input.Days)
		} else if index := slices.IndexFunc(user.Memberships, func(m membership) bool { return m.Project == name }); index >= 0 {
			next.Expires = user.Memberships[index].Expires
		}
		user.Memberships = setMembership(user.Memberships, next)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.closeUnavailable("", false)
	a.record(requestPrincipal(r).user, "프로젝트 멤버 저장", fmt.Sprintf("%s: %s (%s)", name, username, roleLabel(input.Role)))
	w.WriteHeader(http.StatusNoContent)
}

func roleLabel(role string) string {
	if role == roleManager {
		return "프로젝트 관리자"
	}
	return "멤버"
}

// removeMember also lets members leave a project on their own.
func (a *app) removeMember(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	name, username := r.PathValue("name"), strings.ToLower(r.PathValue("username"))
	if username != session.user && !session.account.manages(name) {
		writeStoreError(w, errProjectNotFound)
		return
	}
	removed := false
	err := a.users.change(username, func(user *registeredUser) {
		before := len(user.Memberships)
		user.Memberships = dropMembership(user.Memberships, name)
		removed = len(user.Memberships) != before
	})
	if err == nil && !removed {
		err = errUserNotFound
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.closeUnavailable("", false)
	a.record(session.user, "프로젝트 멤버 제외", name+": "+username)
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) createRequest(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var input struct {
		Project, Reason string
		Days            int
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if !safeText(input.Reason, 300) || !validDays(input.Days) {
		writeError(w, http.StatusBadRequest, "신청 사유(300자 이내)와 기간(최대 365일)을 확인하세요")
		return
	}
	if session.account.Admin {
		writeError(w, http.StatusBadRequest, "시스템 관리자는 모든 프로젝트에 접속할 수 있습니다")
		return
	}
	for _, m := range session.account.Memberships {
		if m.Project == input.Project && m.Expires == nil {
			writeError(w, http.StatusConflict, "이미 참가한 프로젝트입니다")
			return
		}
	}
	id, err := infra.RandomToken(16)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	request := joinRequest{ID: id, Username: session.user, Project: input.Project, Reason: input.Reason, Days: input.Days,
		Status: "pending", Created: time.Now().UTC()}
	err = a.projects.update(func(data *projectData) error {
		index := data.index(request.Project)
		// Members may ask for more time even when the project is closed to newcomers.
		member := slices.ContainsFunc(session.account.Memberships, func(m membership) bool { return m.Project == request.Project })
		if !member && (index < 0 || !data.Projects[index].Accepting) {
			return errProjectNotFound
		}
		answered := 0
		for _, other := range data.Requests {
			if other.Status != "pending" {
				answered++
			} else if other.Username == request.Username && other.Project == request.Project {
				return errRequestConflict
			}
		}
		data.Requests = slices.DeleteFunc(data.Requests, func(q joinRequest) bool {
			if q.Status == "pending" || answered < keptRequests {
				return false
			}
			answered--
			return true
		})
		data.Requests = append(data.Requests, request)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(session.user, "프로젝트 참가 신청", request.Project)
	writeJSON(w, http.StatusCreated, request)
}

// listRequests returns the caller's own requests and those for projects the caller manages, newest first.
func (a *app) listRequests(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	data, err := a.projects.read()
	var users []userProfile
	if err == nil {
		users, err = a.users.list()
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	type requestView struct {
		joinRequest
		Name         string `json:"name"`
		Organization string `json:"organization"`
		Mine         bool   `json:"mine"`
		Manage       bool   `json:"manage"`
	}
	views := []requestView{}
	for _, request := range slices.Backward(data.Requests) {
		view := requestView{joinRequest: request, Mine: session.user != "" && request.Username == session.user, Manage: session.account.manages(request.Project)}
		if !view.Mine && !view.Manage {
			continue
		}
		if index := slices.IndexFunc(users, func(u userProfile) bool { return u.Username == request.Username }); index >= 0 {
			view.Name, view.Organization = users[index].Name, users[index].Organization
		}
		views = append(views, view)
	}
	writeJSON(w, http.StatusOK, views)
}

// answerRequest grants access inside the same update that closes the request, so two managers cannot both answer it.
func (a *app) answerRequest(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	var input struct {
		Allow bool
		Days  int
	}
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validDays(input.Days) {
		writeError(w, http.StatusBadRequest, "기간은 최대 365일입니다")
		return
	}
	var answered joinRequest
	err := a.projects.update(func(data *projectData) error {
		index := slices.IndexFunc(data.Requests, func(q joinRequest) bool { return q.ID == r.PathValue("id") && q.Status == "pending" })
		if index < 0 || !session.account.manages(data.Requests[index].Project) {
			return errRequestNotFound
		}
		request := &data.Requests[index]
		now := time.Now().UTC()
		request.Status, request.DecidedAt, request.DecidedBy = "denied", &now, actorName(session.user)
		if input.Allow {
			request.Status, request.Days = "approved", input.Days
			err := a.users.change(request.Username, func(user *registeredUser) {
				next := membership{Project: request.Project, Role: roleMember, Expires: grantExpiry(input.Days)}
				for _, m := range user.Memberships {
					if m.Project == request.Project {
						next.Role = m.Role // An extension keeps the role.
					}
				}
				user.Memberships = setMembership(user.Memberships, next)
			})
			if err != nil {
				return err
			}
		}
		answered = *request
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	action := "프로젝트 참가 반려"
	if input.Allow {
		action = "프로젝트 참가 승인"
	}
	a.record(session.user, action, answered.Project+": "+answered.Username)
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) cancelRequest(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	err := a.projects.update(func(data *projectData) error {
		before := len(data.Requests)
		data.Requests = slices.DeleteFunc(data.Requests, func(q joinRequest) bool {
			return q.ID == r.PathValue("id") && q.Username == session.user && q.Status == "pending"
		})
		if len(data.Requests) == before {
			return errRequestNotFound
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
