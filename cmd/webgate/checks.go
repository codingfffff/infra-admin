package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"

	"github.com/redis/go-redis/v9"
)

type vmCheck struct {
	Status    string    `json:"status"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
}

type checkReport struct {
	Running bool               `json:"running"`
	VMs     map[string]vmCheck `json:"vms"`
}

// connectionChecks tracks one run at a time, in Redis when db is set.
type connectionChecks struct {
	db      *redis.Client
	mu      sync.Mutex
	running bool
	results map[string]vmCheck
}

func (c *connectionChecks) begin(vms []infra.VM) (bool, error) {
	if len(vms) == 0 {
		return false, nil
	}
	if c.db != nil {
		ids := make([]string, 0, len(vms))
		for _, vm := range vms {
			ids = append(ids, vm.ID)
		}
		return beginSharedChecks(c.db, ids)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return false, nil
	}
	if c.results == nil {
		c.results = make(map[string]vmCheck)
	}
	for _, vm := range vms {
		c.results[vm.ID] = vmCheck{Status: "pending"}
	}
	c.running = true
	return true, nil
}

// finish stores a result, or forgets the VM when status is empty. Results of VMs edited meanwhile are dropped.
func (c *connectionChecks) finish(id string, check vmCheck) {
	if c.db != nil {
		if err := finishSharedCheck(c.db, id, check); err != nil {
			log.Printf("연결 확인 결과 저장 실패: %v", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.results[id].Status != "pending" {
		return
	}
	if check.Status == "" {
		delete(c.results, id)
	} else {
		c.results[id] = check
	}
}

func (c *connectionChecks) end() {
	if c.db != nil {
		ctx, cancel := storageContext()
		defer cancel()
		if err := c.db.Del(ctx, checksLock).Err(); err != nil {
			log.Printf("연결 확인 종료 실패: %v", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
}

func (c *connectionChecks) invalidate(id string) {
	if c.db != nil {
		ctx, cancel := storageContext()
		defer cancel()
		if err := c.db.HDel(ctx, checksKey, id).Err(); err != nil {
			log.Printf("연결 확인 결과 초기화 실패: %v", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.results, id)
}

func (c *connectionChecks) report(vms []infra.VM) (checkReport, error) {
	report := checkReport{VMs: make(map[string]vmCheck)}
	var results map[string]vmCheck
	if c.db != nil {
		var err error
		if results, err = sharedCheckResults(c.db); err != nil {
			return report, err
		}
	} else {
		c.mu.Lock()
		defer c.mu.Unlock()
		results = c.results
	}
	for _, vm := range vms {
		if result, ok := results[vm.ID]; ok {
			report.VMs[vm.ID] = result
			report.Running = report.Running || result.Status == "pending"
		}
	}
	return report, nil
}

func (a *app) checkReport(w http.ResponseWriter, r *http.Request) {
	a.writeChecks(w, r, false)
}

func (a *app) startChecks(w http.ResponseWriter, r *http.Request) {
	a.writeChecks(w, r, true)
}

func (a *app) writeChecks(w http.ResponseWriter, r *http.Request, start bool) {
	session := requestPrincipal(r)
	status := http.StatusOK
	visible, err := a.visibleVMs(session)
	if err == nil && start {
		status = http.StatusAccepted
		err = a.scheduleChecks(session, visible)
	}
	var report checkReport
	if err == nil {
		report, err = a.checks.report(visible)
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, status, report)
}

func (a *app) scheduleChecks(session loginSession, visible []infra.VM) error {
	started, err := a.checks.begin(visible)
	if started && err == nil {
		go a.checkVMs(session, visible)
	}
	return err
}

func (a *app) checkVMs(session loginSession, vms []infra.VM) map[string]vmCheck {
	var mu sync.Mutex
	results := make(map[string]vmCheck, len(vms))
	defer a.checks.end()
	queue := make(chan infra.VM, len(vms))
	for _, vm := range vms {
		queue <- vm
	}
	close(queue)
	var workers sync.WaitGroup
	for range min(6, len(vms)) {
		workers.Go(func() {
			for vm := range queue {
				var check vmCheck
				if session.ctx.Err() == nil && a.mayConnect(session, vm.ID) {
					check = vmCheck{Status: a.checkVM(session.ctx, vm.ID), CheckedAt: time.Now().UTC()}
				}
				if session.ctx.Err() != nil {
					check = vmCheck{}
				}
				a.checks.finish(vm.ID, check)
				mu.Lock()
				results[vm.ID] = check
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	return results
}

func (a *app) checkVM(parent context.Context, id string) string {
	vm, password, err := a.store.SSHCredentials(id)
	if err != nil {
		return "error"
	}
	defer clear(password)
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	client, _, err := a.connectVM(ctx, vm, password, a.hostKeyCallback(vm))
	if err == nil {
		_ = client.Close()
		return "ok"
	}
	return failedCheck(ctx, err)
}

func failedCheck(ctx context.Context, err error) string {
	var dns *net.DNSError
	var network net.Error
	var jump *jumpError
	switch {
	case errors.Is(err, errJumpRoute):
		return "jump_route"
	case errors.As(err, &jump):
		return "jump_failed"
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
