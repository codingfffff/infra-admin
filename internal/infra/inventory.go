package infra

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

type VM struct {
	Owner      string   `json:"owner,omitempty"`
	Notes      string   `json:"notes,omitempty"`
	Workspace  string   `json:"workspace,omitempty"`
	VPNAddress string   `json:"vpnAddress,omitempty"`
	ID         string   `json:"id"`
	Alias      string   `json:"alias"`
	Address    string   `json:"address"`
	Port       int      `json:"port"`
	Username   string   `json:"username"`
	Group      string   `json:"group"`
	Tags       []string `json:"tags"`
	HostsIP    string   `json:"hostsIp"`
	SkipHosts  bool     `json:"skipHosts,omitempty"`
}

type Host struct {
	Alias string `json:"alias"`
	Group string `json:"group"`
	IP    string `json:"ip"`
}

var (
	dnsLabel          = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	sshUser           = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	ErrNotFound       = errors.New("VM을 찾을 수 없습니다")
	ErrConflict       = errors.New("이미 사용 중인 VM 별칭입니다")
	ErrGroupNotFound  = errors.New("VM 그룹을 찾을 수 없습니다")
	ErrGroupConflict  = errors.New("이미 사용 중인 VM 그룹 이름입니다")
	ErrHostKeyChanged = errors.New("이전에 연결한 SSH 서버의 키와 일치하지 않습니다")
)

const ungrouped = "미분류"

func validLabel(value string) bool {
	return value != "" && utf8.RuneCountInString(value) <= 48 &&
		strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}) < 0
}

func validAlias(alias string) bool {
	return alias != "localhost" && net.ParseIP(alias) == nil && dnsLabel.MatchString(alias)
}

func (v VM) Validate() (VM, error) {
	v.Workspace = strings.TrimSpace(v.Workspace)
	if v.Workspace != "" && !validLabel(v.Workspace) || len(v.Owner) > 160 || len(v.Notes) > 4096 {
		return v, errors.New("작업 공간, 담당자 또는 메모 길이를 확인하세요")
	}
	if v.VPNAddress != "" && net.ParseIP(v.VPNAddress) == nil {
		return v, errors.New("VPN 주소는 IP로 입력하세요")
	}
	v.Alias = strings.ToLower(strings.TrimSpace(v.Alias))
	v.Address = strings.ToLower(strings.TrimSpace(v.Address))
	v.Username = strings.TrimSpace(v.Username)
	v.Group = strings.TrimSpace(v.Group)
	v.HostsIP = strings.TrimSpace(v.HostsIP)
	if v.Group == "" {
		v.Group = ungrouped
	}
	if !validAlias(v.Alias) {
		return v, errors.New("VM 별칭은 영문, 숫자, 하이픈으로 입력하세요")
	}
	if net.ParseIP(v.Address) == nil {
		address := strings.TrimSuffix(v.Address, ".")
		if len(address) > 253 || slices.ContainsFunc(strings.Split(address, "."), func(part string) bool { return !dnsLabel.MatchString(part) }) {
			return v, errors.New("유효한 IP 또는 DNS 주소를 입력하세요")
		}
	}
	if !sshUser.MatchString(v.Username) || v.Port < 1 || v.Port > 65535 {
		return v, errors.New("SSH 계정과 포트(1~65535)를 확인하세요")
	}
	if v.HostsIP != "" && net.ParseIP(v.HostsIP) == nil {
		return v, errors.New("hosts용 IP 주소를 확인하세요")
	}
	if !validLabel(v.Group) || len(v.Tags) > 12 {
		return v, errors.New("그룹 이름과 태그 수(최대 12개)를 확인하세요")
	}
	tags := make([]string, 0, len(v.Tags))
	for _, tag := range v.Tags {
		tag = strings.TrimSpace(tag)
		if !validLabel(tag) {
			return v, errors.New("태그는 1~48자로 입력하세요")
		}
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	v.Tags = tags
	return v, nil
}

func (v VM) Host() (Host, bool) {
	if v.SkipHosts {
		return Host{}, false
	}
	ip := v.HostsIP
	if ip == "" && net.ParseIP(v.Address) != nil {
		ip = v.Address
	}
	return Host{Alias: v.Alias, Group: v.Group, IP: ip}, ip != ""
}

func RandomToken(size int) (string, error) {
	data := make([]byte, size)
	_, err := rand.Read(data)
	return hex.EncodeToString(data), err
}

func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".infra-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

type Inventory struct {
	mu     sync.RWMutex
	path   string
	secret cipher.AEAD
	vms    []record
	groups []string
}

type inventoryFile struct {
	VMs    []record `json:"vms"`
	Groups []string `json:"groups"`
}

type record struct {
	VM
	HostKey           string `json:"hostKey,omitempty"`
	EncryptedPassword []byte `json:"encryptedPassword"`
}

func OpenInventory(path, keyPath string) (*Inventory, error) {
	s := &Inventory{path: path, vms: []record{}}
	data, err := os.ReadFile(path)
	if err == nil {
		var inventory inventoryFile
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
			err = json.Unmarshal(data, &inventory)
		} else {
			err = json.Unmarshal(data, &inventory.VMs)
		}
		if err != nil {
			return nil, fmt.Errorf("VM 인벤토리 읽기: %w", err)
		}
		s.vms, s.groups = inventory.VMs, inventory.Groups
		for _, vm := range s.vms {
			if vm.Group != "" && vm.Group != ungrouped && !slices.Contains(s.groups, vm.Group) {
				s.groups = append(s.groups, vm.Group)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	s.secret, err = openKey(keyPath, len(s.vms) != 0)
	if err != nil {
		return nil, fmt.Errorf("SSH 비밀번호 암호화 키: %w", err)
	}
	return s, nil
}

func (s *Inventory) List() []VM {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vms := make([]VM, 0, len(s.vms))
	for _, item := range s.vms {
		vms = append(vms, item.VM)
	}
	return vms
}

func (s *Inventory) SSHCredentials(id string) (VM, []byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	index := slices.IndexFunc(s.vms, func(vm record) bool { return vm.ID == id })
	if index < 0 {
		return VM{}, nil, ErrNotFound
	}
	item := s.vms[index]
	password, err := s.decryptPassword(item)
	return item.VM, password, err
}

func (s *Inventory) decryptPassword(item record) ([]byte, error) {
	size := s.secret.NonceSize()
	if len(item.EncryptedPassword) < size {
		return nil, errors.New("저장된 SSH 비밀번호가 올바르지 않습니다")
	}
	nonce, ciphertext := item.EncryptedPassword[:size], item.EncryptedPassword[size:]
	password, err := s.secret.Open(nil, nonce, ciphertext, item.keyContext())
	if err != nil {
		return nil, errors.New("저장된 SSH 비밀번호를 복호화할 수 없습니다")
	}
	return password, nil
}

func (s *Inventory) encryptPassword(item record, password []byte) ([]byte, error) {
	nonce := make([]byte, s.secret.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.secret.Seal(nonce, nonce, password, item.keyContext()), nil
}

// VerifyHostKey remembers the first key observed for a destination before password authentication.
func (s *Inventory) VerifyHostKey(target VM, key ssh.PublicKey) error {
	return s.verifyKey(target, key, false)
}
func (s *Inventory) VerifyAlternateHostKey(target VM, key ssh.PublicKey) error {
	return s.verifyKey(target, key, true)
}
func (s *Inventory) verifyKey(target VM, key ssh.PublicKey, alternate bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.IndexFunc(s.vms, func(vm record) bool { return vm.ID == target.ID })
	if index < 0 {
		return ErrNotFound
	}
	item := s.vms[index]
	if item.Address != target.Address || item.Port != target.Port || item.Username != target.Username {
		return errors.New("SSH 접속 정보가 변경되었습니다. 다시 연결하세요")
	}
	hostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if alternate && (item.HostKey == "" || item.VPNAddress != target.VPNAddress) {
		return errors.New("기본 주소로 먼저 연결하여 서버 키를 확인하세요")
	}
	if item.HostKey != "" {
		if item.HostKey != hostKey {
			return ErrHostKeyChanged
		}
		return nil
	}
	password, err := s.decryptPassword(item)
	if err != nil {
		return err
	}
	defer clear(password)
	item.HostKey = hostKey
	item.EncryptedPassword, err = s.encryptPassword(item, password)
	if err != nil {
		return err
	}
	next := slices.Clone(s.vms)
	next[index] = item
	return s.save(next, s.groups)
}

func (s *Inventory) save(next []record, groups []string) error {
	data, err := json.MarshalIndent(inventoryFile{VMs: next, Groups: groups}, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteAtomic(s.path, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("VM 인벤토리 저장: %w", err)
	}
	s.vms, s.groups = next, groups
	return nil
}

func (s *Inventory) Put(id string, vm VM, password []byte) (VM, error) {
	vm, err := vm.Validate()
	if err != nil {
		return vm, &ValidationError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.IndexFunc(s.vms, func(existing record) bool { return existing.ID == id })
	if id != "" && index < 0 {
		return vm, ErrNotFound
	}
	if slices.ContainsFunc(s.vms, func(existing record) bool { return existing.Alias == vm.Alias && existing.ID != id }) {
		return vm, ErrConflict
	}
	next := slices.Clone(s.vms)
	vm.ID = id
	if index < 0 {
		vm.ID, err = RandomToken(16)
		if err != nil {
			return vm, err
		}
	}
	item := record{VM: vm}
	if index >= 0 && next[index].Address == vm.Address && next[index].Port == vm.Port {
		item.HostKey = next[index].HostKey
	}
	switch {
	case len(password) > 1024:
		return vm, &ValidationError{errors.New("SSH 비밀번호는 1024바이트 이내로 입력하세요")}
	case len(password) != 0:
		item.EncryptedPassword, err = s.encryptPassword(item, password)
		if err != nil {
			return vm, err
		}
	case index < 0 || next[index].Address != vm.Address || next[index].Port != vm.Port || next[index].Username != vm.Username:
		return vm, &ValidationError{errors.New("새 VM을 등록하거나 SSH 접속 정보를 변경할 때는 SSH 비밀번호를 입력하세요")}
	default:
		item.EncryptedPassword = next[index].EncryptedPassword
	}
	if index < 0 {
		next = append(next, item)
	} else {
		next[index] = item
	}
	groups := s.groups
	if vm.Group != ungrouped && !slices.Contains(groups, vm.Group) {
		groups = append(slices.Clone(groups), vm.Group)
	}
	return vm, s.save(next, groups)
}

func (s *Inventory) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.IndexFunc(s.vms, func(vm record) bool { return vm.ID == id })
	if index < 0 {
		return ErrNotFound
	}
	return s.save(slices.Delete(slices.Clone(s.vms), index, index+1), s.groups)
}

func (v record) keyContext() []byte {
	return []byte(strings.Join([]string{v.ID, v.Address, strconv.Itoa(v.Port), v.Username, v.HostKey}, "\x00"))
}

func openKey(path string, requireExisting bool) (cipher.AEAD, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !requireExisting {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := WriteAtomic(path, key, 0600); err != nil {
			clear(key)
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	defer clear(key)
	if len(key) != 32 {
		return nil, errors.New("키 파일 크기가 올바르지 않습니다")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

type ValidationError struct{ error }
