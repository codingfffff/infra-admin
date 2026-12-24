package ui

import (
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/config"
	"github.com/Gu1llaum-3/sshm/internal/managed"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type managedMode struct {
	load     func() ([]config.SSHHost, error)
	connect  func(string) *exec.Cmd
	check    func(bool) (managed.ConnectionReport, error)
	group    string
	report   managed.ConnectionReport
	epoch    uint
	checking bool
}

type managedHostsMsg struct {
	hosts []config.SSHHost
	err   error
}

type managedSessionMsg struct{ err error }
type managedCheckMsg struct {
	epoch  uint
	report managed.ConnectionReport
	err    error
}
type managedCheckPoll uint

// RunManagedMode uses the SSHM search and host table for server-managed VMs.
func RunManagedMode(hosts []config.SSHHost, load func() ([]config.SSHHost, error), check func(bool) (managed.ConnectionReport, error), connect func(string) *exec.Cmd) error {
	m := NewModel(hosts, "", true, "", true)
	m.searchInput.Placeholder = "VM 또는 태그"
	m.managed = &managedMode{load: load, check: check, connect: connect}
	m.pingManager = nil
	m.historyManager = nil
	m.hosts = m.applyVisibilityFilter(hosts)
	m.applySearchFilter()
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func (m *managedMode) startChecks() tea.Cmd {
	if m.check == nil {
		return nil
	}
	m.epoch++
	m.checking = true
	m.report = managed.ConnectionReport{}
	return m.fetchChecks(true)
}

func (m *managedMode) fetchChecks(start bool) tea.Cmd {
	epoch, check := m.epoch, m.check
	return func() tea.Msg {
		report, err := check(start)
		return managedCheckMsg{epoch: epoch, report: report, err: err}
	}
}

func (m Model) groups() []string {
	seen := make(map[string]bool)
	var groups []string
	for _, host := range m.allHosts {
		if host.ManagedGroup != "" && !seen[host.ManagedGroup] {
			seen[host.ManagedGroup] = true
			groups = append(groups, host.ManagedGroup)
		}
	}
	slices.Sort(groups)
	return append([]string{""}, groups...)
}

func (m *Model) moveManagedTab(delta int) {
	groups := m.groups()
	current := max(0, slices.Index(groups, m.managed.group))
	m.managed.group = groups[(current+delta+len(groups))%len(groups)]
	m.hosts = m.applyVisibilityFilter(m.allHosts)
	m.applySearchFilter()
}

func (m Model) connectionLabel(id string) string {
	status := m.managed.report.VMs[id].Status
	switch status {
	case "ok":
		return "● 접속 가능"
	case "auth_failed":
		return "● 인증 실패"
	case "key_changed":
		return "● 키 변경"
	case "error":
		return "● 접속 불가"
	case "jump_failed":
		return "● 점프 실패"
	case "jump_route":
		return "● 점프 후 실패"
	case "dns_failed":
		return "● DNS 실패"
	case "refused":
		return "● 연결 거부"
	case "timeout":
		return "● 시간 초과"
	case "pending":
		return "◌ 확인 중"
	default:
		if m.managed.checking {
			return "◌ 확인 중"
		}
		return "○ 미확인"
	}
}

func (m Model) managedTabs() string {
	groups := m.groups()
	active := max(0, slices.Index(groups, m.managed.group))
	width := m.managedContentWidth()
	full := make([]string, len(groups))
	for index, label := range groups {
		if index == 0 {
			label = "전체"
		} else if label == "전체" {
			label = "전체 (프로젝트)"
		}
		label = ansi.Truncate(label, max(4, width-13), "…")
		if index == active {
			full[index] = m.styles.Header.Render("[" + label + "]")
		} else {
			full[index] = " " + label + " "
		}
	}
	if row := strings.Join(full, " "); lipgloss.Width(row) <= width {
		return row
	}
	first := 1
	row := full[0]
	if active > 1 {
		first = active
		row += " ‹"
	}
	for index := first; index < len(full); index++ {
		if lipgloss.Width(row+" "+full[index]) > width-2 {
			return row + " ›"
		}
		row += " " + full[index]
	}
	return row
}

func (m Model) managedHeading() string {
	if m.height >= 19 && m.width >= lipgloss.Width(infraAdminBanner)+4 {
		return infraAdminBanner
	}
	return "INFRA-ADMIN"
}

func (m Model) managedAppStyle() lipgloss.Style {
	style := m.styles.App
	if m.height < 15 {
		style = style.PaddingTop(0).PaddingBottom(0)
	}
	if m.width < 22 {
		style = style.PaddingLeft(0).PaddingRight(0)
	}
	return style
}

func (m Model) managedContentWidth() int {
	// Keep one terminal cell clear so writing the right edge cannot trigger a wrap.
	return max(1, m.width-m.managedAppStyle().GetHorizontalFrameSize()-1)
}

const infraAdminBanner = `█████ █   █ █████ ████   ███         ███  ████  █   █ █████ █   █
  █   ██  █ █     █   █ █   █       █   █ █   █ ██ ██   █   ██  █
  █   █ █ █ ████  ████  █████ █████ █████ █   █ █ █ █   █   █ █ █
  █   █  ██ █     █ █   █   █       █   █ █   █ █   █   █   █  ██
█████ █   █ █     █  ██ █   █       █   █ ████  █   █ █████ █   █`

func managedPollCommand(epoch uint) tea.Cmd {
	return tea.Tick(800*time.Millisecond, func(time.Time) tea.Msg { return managedCheckPoll(epoch) })
}
