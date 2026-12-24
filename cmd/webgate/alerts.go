package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

const (
	incidentAfter = 2   // failed scheduled checks in a row, so that one dropped connection alerts nobody
	keptIncidents = 500 // ended incidents kept for reference
	namedInAlert  = 20  // VMs listed by name in one message
)

// alertChannel is a chat webhook. An empty Project covers every VM. URL is encrypted because it grants posting.
type alertChannel struct {
	ID        string     `json:"id"`
	Project   string     `json:"project"`
	Name      string     `json:"name"`
	URL       []byte     `json:"url"`
	LastSent  *time.Time `json:"lastSent,omitempty"`
	LastError string     `json:"lastError"`
}

func (c alertChannel) context() string { return "alert\x00" + c.ID }

// incident is a run of failed scheduled checks. It is reported once Failures reaches incidentAfter and not counted further.
type incident struct {
	ID       string     `json:"id"`
	VMID     string     `json:"vmId"`
	VM       string     `json:"vm"`
	Status   string     `json:"status"`
	Failures int        `json:"failures"`
	Started  time.Time  `json:"started"`
	Ended    *time.Time `json:"ended,omitempty"`
}

type alertData struct {
	Channels  []alertChannel `json:"channels"`
	Incidents []incident     `json:"incidents"`
}

func (d alertData) clone() alertData {
	return alertData{Channels: slices.Clone(d.Channels), Incidents: slices.Clone(d.Incidents)}
}

type alertStore struct {
	db   *cluster // nil when alerts are kept in the local file
	mu   sync.RWMutex
	path string
	data alertData
}

var errAlertNotFound = errors.New("알림 채널을 찾을 수 없습니다")

func (s *alertStore) load(path string) error {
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

func (s *alertStore) read() (alertData, error) {
	if s.db != nil {
		return s.db.alertData()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data, nil
}

func (s *alertStore) update(change func(*alertData) error) error {
	if s.db != nil {
		return s.db.updateAlerts(change)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data.clone()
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

func (d *alertData) channel(id string) int {
	return slices.IndexFunc(d.Channels, func(c alertChannel) bool { return c.ID == id })
}

// vmEvent is an incident that began or ended in the latest check.
type vmEvent struct {
	vm       infra.VM
	incident incident
}

// review applies one scheduled check and returns what to report.
func (d *alertData) review(vms []infra.VM, results map[string]vmCheck, now time.Time) (events []vmEvent, err error) {
	open := make(map[string]incident)
	ended := []incident{}
	for _, item := range d.Incidents {
		if item.Ended != nil {
			ended = append(ended, item)
		} else {
			open[item.VMID] = item
		}
	}
	finish := func(item incident) incident {
		if item.Failures >= incidentAfter {
			item.Ended = &now
			ended = append(ended, item)
		}
		return item
	}
	running := []incident{}
	for _, vm := range vms {
		item, failing := open[vm.ID]
		delete(open, vm.ID)
		check := results[vm.ID]
		switch {
		case check.Status == "": // interrupted
			if failing {
				running = append(running, item)
			}
		case check.Status != "ok":
			if !failing {
				item = incident{VMID: vm.ID, Started: now}
				if item.ID, err = infra.RandomToken(16); err != nil {
					return nil, err
				}
			}
			item.VM, item.Status = vm.Alias, check.Status
			if item.Failures < incidentAfter {
				item.Failures++
				if item.Failures == incidentAfter {
					events = append(events, vmEvent{vm, item})
				}
			}
			running = append(running, item)
		case failing:
			if item = finish(item); item.Ended != nil {
				events = append(events, vmEvent{vm, item})
			}
		}
	}
	for _, item := range open { // The VM was deleted.
		finish(item)
	}
	slices.SortFunc(ended, func(a, b incident) int { return a.Ended.Compare(*b.Ended) })
	d.Incidents = append(ended[max(0, len(ended)-keptIncidents):], running...)
	return events, nil
}

// reviewIncidents records a scheduled check and tells the channels which VMs stopped or resumed answering.
func (a *app) reviewIncidents(ctx context.Context, vms []infra.VM, results map[string]vmCheck) error {
	var events []vmEvent
	var channels []alertChannel
	err := a.alerts.update(func(data *alertData) error {
		var err error
		events, err = data.review(vms, results, time.Now().UTC().Truncate(time.Microsecond)) // PostgreSQL's precision
		channels = data.Channels
		return err
	})
	if err != nil || len(events) == 0 {
		return err
	}
	var sending sync.WaitGroup
	for _, channel := range channels {
		mine := slices.DeleteFunc(slices.Clone(events), func(e vmEvent) bool {
			return channel.Project != "" && channel.Project != workspaceName(e.vm)
		})
		if len(mine) > 0 {
			sending.Go(func() { a.deliver(ctx, channel, alertText(mine, a.origin), 3) })
		}
	}
	sending.Wait()
	return nil
}

var checkNames = map[string]string{"error": "접속 실패", "auth_failed": "인증 실패", "key_changed": "서버 키 변경", "timeout": "시간 초과",
	"refused": "연결 거부", "dns_failed": "DNS 실패", "jump_failed": "점프 호스트 접속 실패", "jump_route": "점프 호스트에서 연결 실패"}

// Names come from project managers. These characters would mention people or add links in chat services.
var plainChat = strings.NewReplacer("<", "‹", ">", "›", "@", "＠", "&", "＆", "[", "(", "]", ")", "`", "'", "*", "", "_", "-")

func alertText(events []vmEvent, origin string) string {
	var failed, recovered []string
	for _, event := range events {
		where := workspaceName(event.vm)
		if label := infra.EnvLabel(event.vm.Env); label != "" {
			where += ", " + label
		}
		line := "• " + plainChat.Replace(event.vm.Alias+" ("+where+")")
		if event.incident.Ended == nil {
			failed = append(failed, line+": "+checkNames[event.incident.Status])
		} else {
			recovered = append(recovered, line+": "+durationText(event.incident.Ended.Sub(event.incident.Started))+" 만에 복구")
		}
	}
	var text strings.Builder
	for _, part := range []struct {
		title string
		lines []string
	}{{"서버 접속 실패", failed}, {"서버 접속 복구", recovered}} {
		if len(part.lines) == 0 {
			continue
		}
		fmt.Fprintf(&text, "%s %d대\n%s\n", part.title, len(part.lines), strings.Join(part.lines[:min(len(part.lines), namedInAlert)], "\n"))
		if more := len(part.lines) - namedInAlert; more > 0 {
			fmt.Fprintf(&text, "• 외 %d대\n", more)
		}
	}
	runes := []rune(text.String())
	return string(runes[:min(len(runes), 1800)]) + origin + "/#vms" // Discord accepts 2,000 characters.
}

func durationText(d time.Duration) string {
	minutes := int(d.Round(time.Minute).Minutes())
	if minutes < 60 {
		return fmt.Sprintf("%d분", max(minutes, 1))
	}
	if minutes < 24*60 {
		return fmt.Sprintf("%d시간 %d분", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%d일 %d시간", minutes/60/24, minutes/60%24)
}

func (a *app) openAlertURL(channel alertChannel) (string, error) {
	address, err := a.store.Open(channel.context(), channel.URL)
	if err != nil {
		return "", errors.New("저장된 알림 주소를 복호화할 수 없습니다")
	}
	return string(address), nil
}

var alertRetryDelay = 3 * time.Second

// deliver sends a message and saves the outcome with the channel, where administrators can see it.
func (a *app) deliver(ctx context.Context, channel alertChannel, text string, attempts int) error {
	address, err := a.openAlertURL(channel)
	for attempt := 1; err == nil; attempt++ {
		var retry bool
		if retry, err = postAlert(ctx, address, text); err == nil || !retry || attempt >= attempts {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt) * alertRetryDelay):
			err = nil
		}
	}
	if err != nil {
		log.Printf("알림 전송 실패: %s: %v", channel.Name, err)
	}
	saveErr := a.alerts.update(func(data *alertData) error {
		if index := data.channel(channel.ID); index >= 0 {
			if err != nil {
				data.Channels[index].LastError = err.Error()
			} else {
				now := time.Now().UTC().Truncate(time.Microsecond)
				data.Channels[index].LastSent, data.Channels[index].LastError = &now, ""
			}
		}
		return nil
	})
	if saveErr != nil {
		log.Printf("알림 결과 저장 실패: %v", saveErr)
	}
	return err
}

// A redirect could lead the message to an address that nobody registered.
var alertClient = &http.Client{Timeout: 8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// postAlert reports whether a failure may pass. Its errors never contain the address.
func postAlert(ctx context.Context, address, text string) (retry bool, err error) {
	target, err := url.Parse(address)
	if err != nil {
		return false, errors.New("알림 주소가 올바르지 않습니다")
	}
	field := "text" // Slack, Mattermost, Google Chat
	if host := target.Hostname(); host == "discord.com" || host == "discordapp.com" {
		field = "content"
	}
	body, err := json.Marshal(map[string]string{field: text})
	if err != nil {
		return false, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("알림 주소가 올바르지 않습니다")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := alertClient.Do(request)
	if err != nil {
		return true, errors.New(target.Hostname() + "에 연결하지 못했습니다")
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode/100 == 2 {
		return false, nil
	}
	return response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500,
		fmt.Errorf("%s에서 오류 %d로 응답했습니다", target.Hostname(), response.StatusCode)
}

type alertChannelView struct {
	ID        string     `json:"id"`
	Project   string     `json:"project"`
	Name      string     `json:"name"`
	Host      string     `json:"host"` // The rest of the address stays on the server.
	LastSent  *time.Time `json:"lastSent,omitempty"`
	LastError string     `json:"lastError"`
}

func (a *app) alertView(channel alertChannel) alertChannelView {
	view := alertChannelView{ID: channel.ID, Project: channel.Project, Name: channel.Name, LastSent: channel.LastSent, LastError: channel.LastError}
	address, err := a.openAlertURL(channel)
	if err != nil {
		view.LastError = err.Error()
	} else if parsed, err := url.Parse(address); err == nil {
		view.Host = parsed.Hostname()
	}
	return view
}

func (a *app) listAlertChannels(w http.ResponseWriter, _ *http.Request) {
	data, err := a.alerts.read()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	views := []alertChannelView{}
	for _, channel := range data.Channels {
		views = append(views, a.alertView(channel))
	}
	slices.SortFunc(views, func(a, b alertChannelView) int { return strings.Compare(a.Name+a.ID, b.Name+b.ID) })
	writeJSON(w, http.StatusOK, views)
}

func (a *app) saveAlertChannel(w http.ResponseWriter, r *http.Request) {
	var input struct{ Project, Name, URL string }
	if err := readJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	next := alertChannel{ID: r.PathValue("id"), Project: input.Project, Name: strings.TrimSpace(input.Name)}
	if !safeText(next.Name, 48) {
		writeError(w, http.StatusBadRequest, "이름은 1~48자로 입력하세요")
		return
	}
	created := next.ID == ""
	address, valid := webAddress(input.URL)
	if !valid && (created || input.URL != "") {
		writeError(w, http.StatusBadRequest, "http:// 또는 https://로 시작하는 웹훅 주소를 입력하세요")
		return
	}
	exists, err := true, error(nil)
	if next.Project != "" {
		exists, err = a.projectExists(next.Project)
	}
	if err == nil && !exists {
		err = errProjectNotFound
	}
	status, action := http.StatusOK, "알림 채널 수정"
	if err == nil && created {
		status, action = http.StatusCreated, "알림 채널 등록"
		next.ID, err = infra.RandomToken(16)
	}
	if err == nil && valid {
		next.URL, err = a.store.Seal(next.context(), []byte(address))
	}
	if err == nil {
		err = a.alerts.update(func(data *alertData) error {
			if created {
				data.Channels = append(data.Channels, next)
				return nil
			}
			index := data.channel(next.ID)
			if index < 0 {
				return errAlertNotFound
			}
			old := data.Channels[index]
			if !valid { // The saved address stays.
				next.URL, next.LastSent, next.LastError = old.URL, old.LastSent, old.LastError
			}
			data.Channels[index] = next
			return nil
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(requestPrincipal(r).user, action, next.Name)
	writeJSON(w, status, a.alertView(next))
}

func (a *app) deleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	var name string
	err := a.alerts.update(func(data *alertData) error {
		index := data.channel(r.PathValue("id"))
		if index < 0 {
			return errAlertNotFound
		}
		name = data.Channels[index].Name
		data.Channels = slices.Delete(data.Channels, index, index+1)
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.record(requestPrincipal(r).user, "알림 채널 삭제", name)
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) testAlertChannel(w http.ResponseWriter, r *http.Request) {
	data, err := a.alerts.read()
	if err != nil {
		writeStoreError(w, err)
		return
	}
	index := data.channel(r.PathValue("id"))
	if index < 0 {
		writeStoreError(w, errAlertNotFound)
		return
	}
	if err := a.deliver(r.Context(), data.Channels[index], "Infra Console 시험 알림입니다. 서버 접속 실패와 복구를 이 채널로 보냅니다.\n"+a.origin, 1); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listIncidents shows the VMs that the account can open. Administrators also see those of deleted VMs.
func (a *app) listIncidents(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	data, err := a.alerts.read()
	var vms []infra.VM
	if err == nil {
		vms, err = a.visibleVMs(session)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	items := []incident{}
	for _, item := range data.Incidents {
		if item.Failures >= incidentAfter && (session.account.Admin || slices.ContainsFunc(vms, hasID(item.VMID))) {
			items = append(items, item)
		}
	}
	slices.SortStableFunc(items, func(a, b incident) int { return b.Started.Compare(a.Started) })
	writeJSON(w, http.StatusOK, items)
}
