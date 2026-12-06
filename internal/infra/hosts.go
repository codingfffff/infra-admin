package infra

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

const hostsBegin = "# BEGIN INFRA ADMIN"
const hostsEnd = "# END INFRA ADMIN"
const bom = "\uFEFF"

func HostsPath() string {
	if runtime.GOOS == "windows" {
		root := os.Getenv("SystemRoot")
		if root == "" {
			root = `C:\Windows`
		}
		return filepath.Join(root, "System32", "drivers", "etc", "hosts")
	}
	return "/etc/hosts"
}

func SyncHosts(path string, entries []Host) (bool, error) {
	return syncHosts(path, entries, nil)
}

func SyncHostsSnapshot(path string, entries []Host, snapshot string) (bool, error) {
	return syncHosts(path, entries, &snapshot)
}

func syncHosts(path string, entries []Host, snapshot *string) (bool, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("hosts 경로가 일반 파일이 아닙니다")
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if snapshot != nil && *snapshot != string(original) {
		return false, errors.New("hosts 파일이 다시 수정되었습니다. 다음 동기화에서 반영합니다")
	}
	next, err := renderHostsBlock(string(original), entries, snapshot != nil)
	if err != nil || next == string(original) {
		return false, err
	}
	// Check for changes made while the file was being parsed.
	current, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if string(current) != string(original) {
		return false, errors.New("hosts 파일이 다른 프로그램에서 수정되었습니다. 다시 동기화하세요")
	}
	if err := WriteAtomic(path, []byte(next), info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("hosts 쓰기 권한을 확인하세요: %w", err)
	}
	return true, nil
}

func renderHosts(original string, entries []Host) (string, error) {
	return renderHostsBlock(original, entries, false)
}

func renderHostsBlock(original string, entries []Host, keepEmpty bool) (string, error) {
	if !utf8.ValidString(original) || strings.ContainsRune(original, 0) {
		return "", errors.New("hosts 파일이 UTF-8 또는 ASCII 형식이어야 합니다")
	}
	prefix := ""
	if strings.HasPrefix(original, bom) {
		prefix, original = bom, strings.TrimPrefix(original, bom)
	}
	lines := strings.SplitAfter(original, "\n")
	start, end := -1, -1
	outside := make(map[string]bool)
	for index, line := range lines {
		switch strings.TrimSpace(line) {
		case hostsBegin:
			if start != -1 {
				return "", errors.New("hosts 관리 블록이 중복되어 있습니다")
			}
			start = index
		case hostsEnd:
			if start == -1 || end != -1 {
				return "", errors.New("hosts 관리 블록의 경계를 확인하세요")
			}
			end = index
		default:
			if start != -1 && end == -1 {
				continue
			}
			record, _, _ := strings.Cut(line, "#")
			fields := strings.Fields(record)
			if len(fields) > 1 && net.ParseIP(fields[0]) != nil {
				for _, alias := range fields[1:] {
					outside[strings.ToLower(strings.TrimSuffix(alias, "."))] = true
				}
			}
		}
	}
	if start != -1 && end == -1 {
		return "", errors.New("hosts 관리 블록의 종료 표시가 없습니다")
	}
	if len(entries) == 0 && !keepEmpty {
		if start == -1 {
			return prefix + original, nil
		}
		return prefix + strings.Join(lines[:start], "") + strings.Join(lines[end+1:], ""), nil
	}
	eol := "\n"
	if strings.Contains(original, "\r\n") || (original == "" && runtime.GOOS == "windows") {
		eol = "\r\n"
	}
	seen := make(map[string]bool)
	for _, entry := range entries {
		if !validHostAlias(entry.Alias) || !validLabel(entry.Group) || net.ParseIP(entry.IP) == nil || seen[entry.Alias] {
			return "", errors.New("서버에서 받은 hosts 항목을 확인하세요")
		}
		if outside[entry.Alias] {
			return "", fmt.Errorf("기존 hosts 항목과 별칭이 겹칩니다: %s", entry.Alias)
		}
		seen[entry.Alias] = true
	}
	block := hostsBegin + eol + strings.ReplaceAll(HostsText(entries), "\n", eol) + hostsEnd + eol
	if start >= 0 {
		return prefix + strings.Join(lines[:start], "") + block + strings.Join(lines[end+1:], ""), nil
	}
	if original != "" && !strings.HasSuffix(original, "\n") {
		original += eol
	}
	return prefix + original + block, nil
}

func ReadManagedHosts(path string) (snapshot string, entries []Host, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	text := strings.TrimPrefix(string(data), bom)
	if _, err := renderHosts(text, nil); err != nil {
		return "", nil, err
	}
	var block strings.Builder
	inside := false
	for _, line := range strings.Split(text, "\n") {
		switch strings.TrimSpace(line) {
		case hostsBegin:
			inside = true
		case hostsEnd:
			inside = false
		default:
			if inside {
				block.WriteString(line)
				block.WriteByte('\n')
			}
		}
	}
	entries, err = ParseHostsText(block.String())
	return string(data), entries, err
}
