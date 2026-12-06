package ui

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/Gu1llaum-3/sshm/internal/config"
	"github.com/Gu1llaum-3/sshm/internal/managed"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestManagedSearchConnectsAndRefreshes(t *testing.T) {
	m := createTestModel()
	m.searchInput.SetValue("db")
	m.applySearchFilter()
	var alias string
	m.managed = &managedMode{
		load: func() ([]config.SSHHost, error) {
			return []config.SSHHost{{Name: "db-new", Hostname: "127.0.0.1", Tags: []string{"운영"}}}, nil
		},
		connect: func(value string) *exec.Cmd {
			alias = value
			return exec.Command("unused")
		},
	}
	m.searchMode = true
	m, cmd := press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || alias != "db-server" {
		t.Fatalf("selected managed host = %q", alias)
	}
	m, cmd = press(t, m, tea.KeyMsg{Type: tea.KeyCtrlR})
	if cmd == nil {
		t.Fatal("managed refresh did not request the web inventory")
	}
	updated, _ := m.Update(cmd())
	m = updated.(Model)
	if len(m.filteredHosts) != 1 || m.filteredHosts[0].Name != "db-new" || m.searchInput.Value() != "db" {
		t.Fatal("managed search was not applied to the refreshed web inventory")
	}
}

func TestManagedViewFitsTerminal(t *testing.T) {
	m := createTestModel()
	m.managed = &managedMode{epoch: 1}
	m.allHosts = nil
	for i := range 12 {
		m.allHosts = append(m.allHosts, config.SSHHost{
			Name: fmt.Sprintf("vm-with-a-long-name-%02d", i), Hostname: "2001:db8:85a3::8a2e:370:7334",
			Tags: []string{"긴-태그-한국어"}, ManagedID: "vm", ManagedGroup: fmt.Sprintf("긴-운영-그룹-%02d", i),
		})
	}
	m.hosts = m.applyVisibilityFilter(m.allHosts)
	m.applySearchFilter()
	var report managed.ConnectionReport
	if err := json.Unmarshal([]byte(`{"vms":{"vm":{"status":"ok"}}}`), &report); err != nil {
		t.Fatal(err)
	}
	updated, _ := m.Update(managedCheckMsg{epoch: 1, report: report})
	m = updated.(Model)
	for _, size := range []tea.WindowSizeMsg{
		{Width: 144, Height: 30}, {Width: 120, Height: 28}, {Width: 90, Height: 24},
		{Width: 56, Height: 18}, {Width: 40, Height: 16}, {Width: 32, Height: 12},
		{Width: 24, Height: 10}, {Width: 20, Height: 10},
	} {
		t.Run(fmt.Sprintf("%dx%d", size.Width, size.Height), func(t *testing.T) {
			updated, _ := m.Update(size)
			view := ansi.Strip(updated.View())
			if width, height := lipgloss.Size(view); width >= size.Width || height > size.Height {
				t.Fatalf("view is %dx%d in a %dx%d terminal", width, height, size.Width, size.Height)
			}
			top, bottom := false, false
			for _, line := range strings.Split(view, "\n") {
				line = strings.TrimSpace(line)
				top = top || (strings.HasPrefix(line, "┌") && strings.HasSuffix(line, "┐"))
				bottom = bottom || (strings.HasPrefix(line, "└") && strings.HasSuffix(line, "┘"))
			}
			if !top || !bottom || !strings.Contains(view, "● 접속 가능") {
				t.Fatalf("view lost the frame or the status label:\n%s", view)
			}
		})
	}
}

func TestManagedTabsAndConnectionStatus(t *testing.T) {
	m := createTestModel()
	m.allHosts = []config.SSHHost{
		{Name: "api", ManagedID: "a", ManagedGroup: "개발"},
		{Name: "db", ManagedID: "b", ManagedGroup: "운영"},
	}
	m.managed = &managedMode{epoch: 1}
	m.hosts = m.applyVisibilityFilter(m.allHosts)
	m.applySearchFilter()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
	m = updated.(Model)
	var report managed.ConnectionReport
	if err := json.Unmarshal([]byte(`{"vms":{"a":{"status":"ok"},"b":{"status":"error"}}}`), &report); err != nil {
		t.Fatal(err)
	}
	updated, _ = m.Update(managedCheckMsg{epoch: 1, report: report})
	m = updated.(Model)
	if rows := m.table.Rows(); len(rows) != 2 || !strings.Contains(rows[0][3], "접속 가능") || !strings.Contains(rows[1][3], "접속 불가") {
		t.Fatalf("connection status rows = %v", rows)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "● 접속 가능") || !strings.Contains(view, "● 접속 불가") {
		t.Fatalf("connection status labels were truncated:\n%s", view)
	}
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyTab})
	if len(m.filteredHosts) != 1 || m.filteredHosts[0].Name != "api" {
		t.Fatal("Tab did not filter the VM list by group")
	}
	view := m.View()
	if !strings.Contains(view, strings.SplitN(infraAdminBanner, "\n", 2)[0]) || !strings.Contains(view, "[개발]") {
		t.Fatal("large title or selected VM group is missing")
	}
	m, _ = press(t, m, tea.KeyMsg{Type: tea.KeyShiftTab})
	if len(m.filteredHosts) != 2 || !strings.Contains(m.managedTabs(), "[전체]") {
		t.Fatal("Shift+Tab did not restore the complete VM list")
	}
}
