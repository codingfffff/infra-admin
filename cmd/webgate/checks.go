package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

type vmCheck struct {
	Status    string    `json:"status"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
}

type checkReport struct {
	Running bool               `json:"running"`
	VMs     map[string]vmCheck `json:"vms"`
}

type connectionChecks struct {
	mu sync.Mutex
	checkReport
}

func (c *connectionChecks) invalidate(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.VMs, id)
}

func (a *app) checkReport(w http.ResponseWriter, r *http.Request) {
	visible := a.visibleVMs(requestPrincipal(r))
	a.checks.mu.Lock()
	report := a.checks.forVMs(visible)
	a.checks.mu.Unlock()
	writeJSON(w, http.StatusOK, report)
}

func (a *app) startChecks(w http.ResponseWriter, r *http.Request) {
	session := requestPrincipal(r)
	visible := a.visibleVMs(session)
	report := a.scheduleChecks(session, visible)
	writeJSON(w, http.StatusAccepted, report)
}

func (a *app) scheduleChecks(session loginSession, visible []infra.VM) checkReport {
	a.checks.mu.Lock()
	if !a.checks.Running {
		if a.checks.VMs == nil {
			a.checks.VMs = make(map[string]vmCheck)
		}
		for _, vm := range visible {
			a.checks.VMs[vm.ID] = vmCheck{Status: "pending"}
		}
		if len(visible) > 0 {
			a.checks.Running = true
			go a.checkVMs(session, visible)
		}
	}
	report := a.checks.forVMs(visible)
	a.checks.mu.Unlock()
	return report
}

func (c *connectionChecks) forVMs(vms []infra.VM) checkReport {
	report := checkReport{VMs: make(map[string]vmCheck)}
	for _, vm := range vms {
		if result, ok := c.VMs[vm.ID]; ok {
			report.VMs[vm.ID] = result
			report.Running = report.Running || result.Status == "pending"
		}
	}
	return report
}

func (a *app) checkVMs(session loginSession, vms []infra.VM) {
	queue := make(chan infra.VM, len(vms))
	for _, vm := range vms {
		queue <- vm
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(6, len(vms)) {
		workers.Go(func() {
			for vm := range queue {
				status := ""
				if session.ctx.Err() == nil && a.mayConnect(session, vm.ID) {
					status = a.checkVM(session.ctx, vm.ID)
				}
				a.checks.mu.Lock()
				if a.checks.VMs[vm.ID].Status == "pending" {
					if status == "" || session.ctx.Err() != nil {
						delete(a.checks.VMs, vm.ID)
					} else {
						a.checks.VMs[vm.ID] = vmCheck{Status: status, CheckedAt: time.Now().UTC()}
					}
				}
				a.checks.mu.Unlock()
			}
		})
	}
	workers.Wait()
	a.checks.mu.Lock()
	a.checks.Running = false
	a.checks.mu.Unlock()
}

func (a *app) checkVM(parent context.Context, id string) string {
	vm, password, err := a.store.SSHCredentials(id)
	if err != nil {
		return "error"
	}
	defer clear(password)
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	client, _, err := openSSH(ctx, vm, password, a.hostKeyCallback(vm))
	if err == nil {
		_ = client.Close()
		return "ok"
	}
	return failedCheck(ctx, err)
}

func failedCheck(ctx context.Context, err error) string {
	var dns *net.DNSError
	var network net.Error
	switch {
	case errors.As(err, &dns):
		return "dns_failed"
	case errors.Is(err, syscall.ECONNREFUSED) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10061)): // WSAECONNREFUSED
		return "refused"
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.Is(err, infra.ErrHostKeyChanged):
		return "key_changed"
	case strings.Contains(err.Error(), "unable to authenticate"):
		return "auth_failed"
	default:
		return "error"
	}
}
