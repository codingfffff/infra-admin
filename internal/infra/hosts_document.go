package infra

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
)

var ErrHostsRevision = errors.New("hosts가 다른 곳에서 수정되었습니다. 최신 내용을 불러오세요")

type HostsDocument struct {
	Text     string `json:"text"`
	Revision string `json:"revision"`
}

// HostOverrides maps a hostname to its edited entry, or to nil when the VM default was removed.
type HostOverrides map[string]*Host

// HostsBackend persists hosts edits. Update must run its callback exclusively.
type HostsBackend interface {
	Read() (HostOverrides, error)
	Update(func(HostOverrides) (HostOverrides, error)) error
}

type HostsDocuments struct {
	vms     *Inventory
	backend HostsBackend
}

type fileHosts struct {
	mu        sync.Mutex
	path      string
	overrides HostOverrides
}

func (f *fileHosts) Read() (HostOverrides, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overrides, nil
}

func (f *fileHosts) Update(change func(HostOverrides) (HostOverrides, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	next, err := change(f.overrides)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteAtomic(f.path, append(raw, '\n'), 0600); err != nil {
		return err
	}
	f.overrides = next
	return nil
}

func OpenHostsDocuments(path string, vms *Inventory) (*HostsDocuments, error) {
	overrides := make(HostOverrides)
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &overrides); err != nil {
			return nil, fmt.Errorf("hosts 설정 읽기: %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return OpenSharedHostsDocuments(&fileHosts{path: path, overrides: overrides}, vms), nil
}

func OpenSharedHostsDocuments(backend HostsBackend, vms *Inventory) *HostsDocuments {
	return &HostsDocuments{vms: vms, backend: backend}
}

// ImportFrom copies the edits of another document.
func (s *HostsDocuments) ImportFrom(source *HostsDocuments) error {
	from, err := source.backend.Read()
	if err != nil {
		return err
	}
	return s.backend.Update(func(HostOverrides) (HostOverrides, error) { return from, nil })
}

func (s *HostsDocuments) defaults() (map[string]Host, error) {
	vms, err := s.vms.List()
	if err != nil {
		return nil, err
	}
	defaults := make(map[string]Host)
	for _, vm := range vms {
		if host, ok := vm.Host(); ok {
			host.IP = net.ParseIP(host.IP).String()
			defaults[host.Alias] = host
		}
	}
	return defaults, nil
}

func (s *HostsDocuments) Current() (HostsDocument, error) {
	entries, err := s.Entries()
	return newHostsDocument(entries), err
}

func (s *HostsDocuments) Entries() ([]Host, error) {
	defaults, err := s.defaults()
	if err != nil {
		return nil, err
	}
	overrides, err := s.backend.Read()
	return overrides.resolve(defaults), err
}

func (overrides HostOverrides) resolve(defaults map[string]Host) []Host {
	entries := make([]Host, 0, len(defaults)+len(overrides))
	for alias, host := range defaults {
		if _, overridden := overrides[alias]; !overridden {
			entries = append(entries, host)
		}
	}
	for _, item := range overrides {
		if item != nil {
			entries = append(entries, *item)
		}
	}
	return entries
}

func (s *HostsDocuments) Update(document HostsDocument) (HostsDocument, error) {
	entries, err := ParseHostsText(document.Text)
	if err != nil {
		return HostsDocument{}, &ValidationError{err}
	}
	err = s.backend.Update(func(current HostOverrides) (HostOverrides, error) {
		defaults, err := s.defaults()
		if err != nil {
			return nil, err
		}
		if document.Revision != newHostsDocument(current.resolve(defaults)).Revision {
			return nil, ErrHostsRevision
		}
		proposed := indexHosts(entries)
		overrides := make(HostOverrides)
		for alias := range defaults {
			if _, present := proposed[alias]; !present {
				overrides[alias] = nil
			}
		}
		for alias, entry := range proposed {
			if defaults[alias] != entry {
				overrides[alias] = &entry
			}
		}
		return overrides, nil
	})
	if err != nil {
		return HostsDocument{}, err
	}
	return newHostsDocument(entries), nil
}

func newHostsDocument(entries []Host) HostsDocument {
	text := HostsText(entries)
	sum := sha256.Sum256([]byte(text))
	return HostsDocument{Text: text, Revision: hex.EncodeToString(sum[:])}
}

// HostsText keeps the "그룹" heading, because older CLIs find the entries of each project by it.
func HostsText(entries []Host) string {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b Host) int {
		if a.Group != b.Group {
			return strings.Compare(a.Group, b.Group)
		}
		return strings.Compare(a.Alias, b.Alias)
	})
	var text strings.Builder
	group := ""
	for _, entry := range entries {
		if entry.Group != group {
			group = entry.Group
			fmt.Fprintf(&text, "# 그룹: %s\n", group)
		}
		fmt.Fprintf(&text, "%-39s %s\n", entry.IP, entry.Alias)
	}
	return text.String()
}

func ParseHostsText(text string) ([]Host, error) {
	entries := []Host{}
	seen := make(map[string]bool)
	group := DefaultProject
	for lineNumber, line := range strings.Split(strings.TrimPrefix(text, bom), "\n") {
		line = strings.TrimSpace(line)
		name, ok := strings.CutPrefix(line, "# 프로젝트:")
		if !ok {
			name, ok = strings.CutPrefix(line, "# 그룹:")
		}
		if ok {
			group = strings.TrimSpace(name)
			if !validLabel(group) {
				return nil, fmt.Errorf("%d번째 줄의 프로젝트 이름을 확인하세요", lineNumber+1)
			}
			continue
		}
		record, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(record)
		if len(fields) == 0 {
			continue
		}
		ip := net.ParseIP(fields[0])
		if len(fields) < 2 || ip == nil {
			return nil, fmt.Errorf("%d번째 줄에 IP 주소와 호스트 이름을 입력하세요", lineNumber+1)
		}
		for _, name := range fields[1:] {
			alias := strings.ToLower(strings.TrimSuffix(name, "."))
			if !validHostAlias(alias) || seen[alias] {
				return nil, fmt.Errorf("%d번째 줄에서 중복되거나 잘못된 호스트 이름 %q을(를) 확인하세요", lineNumber+1, name)
			}
			if len(entries) >= 1000 {
				return nil, errors.New("hosts 항목은 최대 1,000개까지 저장할 수 있습니다")
			}
			entries = append(entries, Host{Alias: alias, Group: group, IP: ip.String()})
			seen[alias] = true
		}
	}
	return entries, nil
}

func validHostAlias(name string) bool {
	if len(name) > 253 || name == "localhost" || net.ParseIP(name) != nil {
		return false
	}
	return !slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return !dnsLabel.MatchString(part) })
}

func indexHosts(entries []Host) map[string]Host {
	index := make(map[string]Host, len(entries))
	for _, host := range entries {
		index[host.Alias] = host
	}
	return index
}

// MergeHosts applies edits by hostname and leaves simultaneous competing edits for the user to resolve.
func MergeHosts(base, local, remote []Host) ([]Host, error) {
	before, edits, current := indexHosts(base), indexHosts(local), indexHosts(remote)
	changed := make(map[string]bool, len(before)+len(edits))
	for alias := range before {
		changed[alias] = true
	}
	for alias := range edits {
		changed[alias] = true
	}
	for alias := range changed {
		if edits[alias] == before[alias] {
			continue
		}
		if current[alias] != before[alias] && current[alias] != edits[alias] {
			return nil, fmt.Errorf("웹과 PC에서 %s 항목을 동시에 수정했습니다. 양쪽 값을 맞춘 뒤 다시 동기화하세요", alias)
		}
		if entry, present := edits[alias]; present {
			current[alias] = entry
		} else {
			delete(current, alias)
		}
	}
	merged := make([]Host, 0, len(current))
	for _, entry := range current {
		merged = append(merged, entry)
	}
	return merged, nil
}
