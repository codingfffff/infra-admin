package infra

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
)

type HostCandidate struct {
	Name  string `json:"name"`
	Alias string `json:"alias"`
	IP    string `json:"ip"`
}

func readSystemHosts(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const maxSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSize {
		return "", errors.New("hosts 파일은 최대 1 MiB까지 읽을 수 있습니다")
	}
	return strings.TrimPrefix(string(data), bom), nil
}

func systemHostFields(line string) (net.IP, []string) {
	record, _, _ := strings.Cut(line, "#")
	fields := strings.Fields(record)
	if len(fields) < 2 {
		return nil, nil
	}
	return net.ParseIP(fields[0]), fields[1:]
}

func ReadHostCandidates(path string) ([]HostCandidate, error) {
	text, err := readSystemHosts(path)
	if err != nil {
		return nil, err
	}
	entries := []HostCandidate{}
	seen := make(map[HostCandidate]bool)
	managed := false
	for line := range strings.SplitSeq(text, "\n") {
		switch strings.TrimSpace(line) {
		case hostsBegin:
			managed = true
		case hostsEnd:
			managed = false
		}
		if managed {
			continue
		}
		ip, names := systemHostFields(line)
		if ip == nil {
			continue
		}
		for _, value := range names {
			name := strings.ToLower(strings.TrimSuffix(value, "."))
			alias, _, _ := strings.Cut(name, ".")
			entry := HostCandidate{Name: name, Alias: alias, IP: ip.String()}
			if name == LocalDomain || alias == "broadcasthost" || !validAlias(alias) || !validHostAlias(name) || seen[entry] {
				continue
			}
			entries = append(entries, entry)
			seen[entry] = true
		}
	}
	return entries, nil
}

// LocalDomainMapped reports whether the local domain maps exclusively to 127.0.0.1.
func LocalDomainMapped(path string) bool {
	text, err := readSystemHosts(path)
	if err != nil {
		return false
	}
	found := false
	for line := range strings.SplitSeq(text, "\n") {
		ip, names := systemHostFields(line)
		if ip == nil {
			continue
		}
		for _, name := range names {
			if strings.EqualFold(strings.TrimSuffix(name, "."), LocalDomain) {
				if ip.String() != "127.0.0.1" {
					return false
				}
				found = true
			}
		}
	}
	return found
}
