package main

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// statusScript only reads. It goes to sh as input, so it does not depend on the account's login shell.
// df comes last because it can hang on a dead network mount.
const statusScript = `LC_ALL=C; export LC_ALL
echo @system; grep '^PRETTY_NAME=' /etc/os-release; uname -sr
echo @uptime; cat /proc/uptime
echo @load; cat /proc/loadavg
echo @cpu; grep -c '^processor' /proc/cpuinfo; grep '^cpu ' /proc/stat; sleep 1; grep '^cpu ' /proc/stat
echo @memory; cat /proc/meminfo
echo @disk; df -Pk
`

type usage struct {
	Total uint64 `json:"total"` // bytes
	Used  uint64 `json:"used"`
}

type diskUsage struct {
	Mount string `json:"mount"`
	usage
	Percent int `json:"percent"` // as df reports it, without the space reserved for root
}

type serverStatus struct {
	System    string      `json:"system"`
	Kernel    string      `json:"kernel"`
	Uptime    int64       `json:"uptime"` // seconds
	Load      []float64   `json:"load"`
	CPUs      int         `json:"cpus"`
	CPU       *float64    `json:"cpu"` // percent, over one second
	Memory    *usage      `json:"memory"`
	Swap      *usage      `json:"swap"`
	Disks     []diskUsage `json:"disks"`
	CheckedAt time.Time   `json:"checkedAt"`
}

// cappedBuffer keeps the start of a command's output, readable even while the command still runs.
type cappedBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, data[:min(len(data), 256<<10-len(b.data))]...)
	return len(data), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

func (a *app) showStatus(w http.ResponseWriter, r *http.Request) {
	task, err := a.startTask(w, r, "", taskLimit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer task.close()
	session, err := task.client.NewSession()
	if err != nil {
		writeStoreError(w, task.fileError(err))
		return
	}
	defer session.Close()
	var output cappedBuffer
	session.Stdin, session.Stdout = strings.NewReader(statusScript), &output
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = session.Run("sh") // Missing files only leave their part out.
	}()
	select {
	case <-done:
	case <-time.After(taskLimit / 2): // Shows what arrived before a command hung.
	case <-task.ctx.Done():
	}
	status := parseStatus(output.String())
	if status.Memory == nil && status.Load == nil && status.Disks == nil {
		writeError(w, http.StatusBadGateway, "상태를 읽지 못했습니다. 명령을 실행할 수 있는 Linux 서버에서만 볼 수 있습니다")
		return
	}
	status.CheckedAt = time.Now().UTC()
	writeJSON(w, http.StatusOK, status)
}

func parseStatus(output string) serverStatus {
	var status serverStatus
	section := ""
	var ticks [][2]uint64 // total and idle
	memory := make(map[string]uint64)
	devices := make(map[string]bool)
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if name, ok := strings.CutPrefix(line, "@"); ok {
			section = name
			continue
		}
		switch section {
		case "system":
			if name, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				status.System = strings.Trim(name, `"'`)
			} else {
				status.Kernel = line
			}
		case "uptime":
			seconds, _ := strconv.ParseFloat(fields[0], 64)
			status.Uptime = int64(seconds)
		case "load":
			for _, field := range fields[:min(3, len(fields))] {
				if value, err := strconv.ParseFloat(field, 64); err == nil {
					status.Load = append(status.Load, value)
				}
			}
		case "cpu":
			if fields[0] != "cpu" {
				status.CPUs, _ = strconv.Atoi(fields[0])
				continue
			}
			var tick [2]uint64
			for index, field := range fields[1:min(9, len(fields))] { // Later fields repeat guest time.
				value, _ := strconv.ParseUint(field, 10, 64)
				tick[0] += value
				if index == 3 || index == 4 { // idle and iowait
					tick[1] += value
				}
			}
			ticks = append(ticks, tick)
		case "memory":
			if len(fields) >= 2 {
				value, _ := strconv.ParseUint(fields[1], 10, 64)
				memory[strings.TrimSuffix(fields[0], ":")] = value << 10
			}
		case "disk":
			if disk, device, ok := parseDisk(fields); ok && !devices[device] {
				devices[device] = true // Containers mount one disk in many places.
				status.Disks = append(status.Disks, disk)
			}
		}
	}
	if len(ticks) == 2 && ticks[1][0] > ticks[0][0] && ticks[1][1] >= ticks[0][1] {
		total, idle := float64(ticks[1][0]-ticks[0][0]), float64(ticks[1][1]-ticks[0][1])
		busy := max(0, 100*(1-idle/total))
		status.CPU = &busy
	}
	if total := memory["MemTotal"]; total != 0 {
		free, ok := memory["MemAvailable"]
		if !ok { // Kernels before 3.14
			free = memory["MemFree"] + memory["Buffers"] + memory["Cached"]
		}
		status.Memory = &usage{total, total - min(free, total)}
	}
	if total := memory["SwapTotal"]; total != 0 {
		status.Swap = &usage{total, total - min(memory["SwapFree"], total)}
	}
	slices.SortStableFunc(status.Disks, func(a, b diskUsage) int { return cmp.Compare(b.Percent, a.Percent) })
	status.Disks = status.Disks[:min(len(status.Disks), 20)]
	return status
}

// parseDisk reads a line of df -Pk and skips memory, images and other file systems that cannot run full.
func parseDisk(fields []string) (diskUsage, string, bool) {
	// The device may contain spaces, and so may the mount point.
	index := slices.IndexFunc(fields, func(field string) bool { return strings.HasSuffix(field, "%") })
	if index < 4 || index+1 >= len(fields) {
		return diskUsage{}, "", false
	}
	device, mount := strings.Join(fields[:index-3], " "), strings.Join(fields[index+1:], " ")
	total, e1 := strconv.ParseUint(fields[index-3], 10, 64)
	used, e2 := strconv.ParseUint(fields[index-2], 10, 64)
	percent, e3 := strconv.Atoi(strings.TrimSuffix(fields[index], "%"))
	real := strings.HasPrefix(device, "/dev/") && !strings.HasPrefix(device, "/dev/loop") || strings.Contains(device, ":/") || strings.HasPrefix(device, "//") || mount == "/"
	if e1 != nil || e2 != nil || e3 != nil || total == 0 || !real {
		return diskUsage{}, "", false
	}
	return diskUsage{Mount: mount, usage: usage{total << 10, used << 10}, Percent: percent}, device, true
}
