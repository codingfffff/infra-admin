package infra

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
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
	Auth       string   `json:"auth,omitempty"` // empty for a password, or AuthKey
	Group      string   `json:"group"`
	Env        string   `json:"env,omitempty"` // empty, dev, stg or prd
	Tags       []string `json:"tags"`
	HostsIP    string   `json:"hostsIp"`
	Jump       string   `json:"jump,omitempty"` // ID of the VM that SSH connections go through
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
	ErrJumpInUse      = errors.New("다른 서버가 점프 호스트로 사용하고 있습니다. 그 서버의 점프 호스트를 먼저 바꾸세요")
	ErrGroupNotFound  = errors.New("VM 그룹을 찾을 수 없습니다")
	ErrGroupConflict  = errors.New("이미 사용 중인 VM 그룹 이름입니다")
	ErrHostKeyChanged = errors.New("이전에 연결한 SSH 서버의 키와 일치하지 않습니다")
)

const ungrouped = "미분류"

// EnvLabel names a VM's environment, or returns nothing when it is not set or unknown.
func EnvLabel(env string) string {
	switch env {
	case "dev":
		return "개발"
	case "stg":
		return "스테이징"
	case "prd":
		return "운영"
	}
	return ""
}

// AuthKey marks a VM whose stored secret is an SSH private key instead of a password.
const AuthKey = "key"

// PrepareKey checks a private key and removes its passphrase, since the inventory encrypts what it stores.
func PrepareKey(key, passphrase []byte) ([]byte, error) {
	var raw any
	var err error
	if len(passphrase) == 0 {
		raw, err = ssh.ParseRawPrivateKey(key)
	} else {
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(key, passphrase)
	}
	var locked *ssh.PassphraseMissingError
	switch {
	case errors.As(err, &locked):
		return nil, &ValidationError{errors.New("암호가 걸린 키입니다. 키 암호를 입력하세요")}
	case errors.Is(err, x509.IncorrectPasswordError):
		return nil, &ValidationError{errors.New("키 암호가 올바르지 않습니다")}
	case err != nil:
		return nil, &ValidationError{errors.New("SSH 개인 키 형식을 확인하세요. 공개 키(.pub)나 PuTTY 키(.ppk)는 사용할 수 없습니다")}
	}
	block, err := ssh.MarshalPrivateKey(raw, "")
	if err != nil {
		return nil, &ValidationError{errors.New("지원하지 않는 SSH 키 종류입니다")}
	}
	return pem.EncodeToMemory(block), nil
}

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
		return v, errors.New("프로젝트, 담당자 또는 메모 길이를 확인하세요")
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
	if v.Auth != "" && v.Auth != AuthKey {
		return v, errors.New("SSH 인증 방식을 확인하세요")
	}
	if v.Env != "" && EnvLabel(v.Env) == "" {
		return v, errors.New("환경은 개발, 스테이징, 운영 중에서 선택하세요")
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

// InventoryBackend persists the VM list. Update must run its callback exclusively and store the result atomically.
type InventoryBackend interface {
	Read() (InventoryData, error)
	Update(func(*InventoryData) error) error
}

type Inventory struct {
	backend InventoryBackend
	secret  cipher.AEAD
}

type InventoryData struct {
	VMs    []Record `json:"vms"`
	Groups []string `json:"groups"`
}

type Record struct {
	VM
	HostKey           string `json:"hostKey,omitempty"`
	EncryptedPassword []byte `json:"encryptedPassword"`
}

// errUnchanged ends an update early without writing or reporting a failure.
var errUnchanged = errors.New("변경 없음")

type fileInventory struct {
	mu   sync.RWMutex
	path string
	data InventoryData
}

func (f *fileInventory) Read() (InventoryData, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.data, nil
}

func (f *fileInventory) Update(change func(*InventoryData) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := InventoryData{VMs: slices.Clone(f.data.VMs), Groups: slices.Clone(f.data.Groups)}
	if err := change(&next); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteAtomic(f.path, append(raw, '\n'), 0600); err != nil {
		return fmt.Errorf("VM 인벤토리 저장: %w", err)
	}
	f.data = next
	return nil
}

func OpenInventory(path, keyPath string) (*Inventory, error) {
	inventory := InventoryData{VMs: []Record{}}
	data, err := os.ReadFile(path)
	if err == nil {
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
			err = json.Unmarshal(data, &inventory)
		} else {
			err = json.Unmarshal(data, &inventory.VMs)
		}
		if err != nil {
			return nil, fmt.Errorf("VM 인벤토리 읽기: %w", err)
		}
		for _, vm := range inventory.VMs {
			if vm.Group != "" && vm.Group != ungrouped && !slices.Contains(inventory.Groups, vm.Group) {
				inventory.Groups = append(inventory.Groups, vm.Group)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	return OpenSharedInventory(&fileInventory{path: path, data: inventory}, keyPath, len(inventory.VMs) == 0)
}

// OpenSharedInventory uses an external backend. createKey must be false once any password has been encrypted.
func OpenSharedInventory(backend InventoryBackend, keyPath string, createKey bool) (*Inventory, error) {
	secret, err := openKey(keyPath, !createKey)
	if err != nil {
		return nil, fmt.Errorf("SSH 비밀번호 암호화 키: %w", err)
	}
	return &Inventory{backend: backend, secret: secret}, nil
}

func (s *Inventory) update(change func(*InventoryData) error) error {
	if err := s.backend.Update(change); !errors.Is(err, errUnchanged) {
		return err
	}
	return nil
}

func (d InventoryData) index(id string) int {
	return slices.IndexFunc(d.VMs, func(vm Record) bool { return vm.ID == id })
}

func (s *Inventory) List() ([]VM, error) {
	data, err := s.backend.Read()
	if err != nil {
		return nil, err
	}
	vms := make([]VM, 0, len(data.VMs))
	for _, item := range data.VMs {
		vms = append(vms, item.VM)
	}
	return vms, nil
}

func (s *Inventory) SSHCredentials(id string) (VM, []byte, error) {
	data, err := s.backend.Read()
	if err != nil {
		return VM{}, nil, err
	}
	index := data.index(id)
	if index < 0 {
		return VM{}, nil, ErrNotFound
	}
	item := data.VMs[index]
	password, err := s.decryptPassword(item)
	return item.VM, password, err
}

// ImportFrom copies another inventory into this empty one, encrypting its passwords with this inventory's key.
func (s *Inventory) ImportFrom(source *Inventory) error {
	from, err := source.backend.Read()
	if err != nil {
		return err
	}
	return s.update(func(data *InventoryData) error {
		if len(data.VMs) != 0 || len(data.Groups) != 0 {
			return errors.New("이미 등록된 VM 또는 그룹이 있어 가져올 수 없습니다")
		}
		for _, item := range from.VMs {
			password, err := source.decryptPassword(item)
			if err != nil {
				return fmt.Errorf("%s: %w", item.Alias, err)
			}
			item.EncryptedPassword, err = s.encryptPassword(item, password)
			clear(password)
			if err != nil {
				return err
			}
			data.VMs = append(data.VMs, item)
		}
		data.Groups = from.Groups
		return nil
	})
}

func (s *Inventory) decryptPassword(item Record) ([]byte, error) {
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

func (s *Inventory) encryptPassword(item Record, password []byte) ([]byte, error) {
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
	return s.update(func(data *InventoryData) error {
		index := data.index(target.ID)
		if index < 0 {
			return ErrNotFound
		}
		item := data.VMs[index]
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
			return errUnchanged
		}
		return s.setHostKey(&data.VMs[index], hostKey)
	})
}

// ResetHostKey forgets a VM's SSH server key so the next connection records the new one.
func (s *Inventory) ResetHostKey(id string) error {
	return s.update(func(data *InventoryData) error {
		index := data.index(id)
		if index < 0 {
			return ErrNotFound
		}
		if data.VMs[index].HostKey == "" {
			return errUnchanged
		}
		return s.setHostKey(&data.VMs[index], "")
	})
}

// setHostKey re-encrypts the password because the host key is part of its authenticated context.
func (s *Inventory) setHostKey(item *Record, hostKey string) error {
	password, err := s.decryptPassword(*item)
	if err != nil {
		return err
	}
	defer clear(password)
	item.HostKey = hostKey
	item.EncryptedPassword, err = s.encryptPassword(*item, password)
	return err
}

// checkJump allows one hop: a jump host is reached directly.
func (d InventoryData) checkJump(vm VM) error {
	if vm.Jump == "" {
		return nil
	}
	index := d.index(vm.Jump)
	switch {
	case index < 0:
		return &ValidationError{errors.New("점프 호스트로 쓸 서버를 찾을 수 없습니다")}
	case vm.Jump == vm.ID:
		return &ValidationError{errors.New("서버 자신을 점프 호스트로 지정할 수 없습니다")}
	case d.VMs[index].Jump != "":
		return &ValidationError{errors.New("다른 점프 호스트를 거치는 서버는 점프 호스트로 쓸 수 없습니다")}
	case vm.ID != "" && d.jumps(vm.ID):
		return ErrJumpInUse
	}
	return nil
}

// jumps reports whether other VMs are reached through this one.
func (d InventoryData) jumps(id string) bool {
	return slices.ContainsFunc(d.VMs, func(vm Record) bool { return vm.Jump == id })
}

func (s *Inventory) Put(id string, vm VM, password []byte) (VM, error) {
	return s.put(id, vm, password, InventoryData.checkJump)
}

// PutPersonal saves one user's login to a VM of another inventory, which is also where its jump host is.
func (s *Inventory) PutPersonal(id string, vm VM, password []byte) (VM, error) {
	return s.put(id, vm, password, func(InventoryData, VM) error { return nil })
}

func (s *Inventory) put(id string, vm VM, password []byte, checkJump func(InventoryData, VM) error) (VM, error) {
	vm, err := vm.Validate()
	if err != nil {
		return vm, &ValidationError{err}
	}
	if vm.Auth == "" && len(password) > 1024 {
		return vm, &ValidationError{errors.New("SSH 비밀번호는 1024바이트 이내로 입력하세요")}
	}
	if vm.Auth == AuthKey && len(password) != 0 {
		if _, err := ssh.ParsePrivateKey(password); err != nil {
			return vm, &ValidationError{errors.New("SSH 개인 키 형식을 확인하세요")}
		}
	}
	vm.ID = id
	err = s.update(func(data *InventoryData) error {
		index := data.index(id)
		if id != "" && index < 0 {
			return ErrNotFound
		}
		if slices.ContainsFunc(data.VMs, func(existing Record) bool { return existing.Alias == vm.Alias && existing.ID != id }) {
			return ErrConflict
		}
		if err := checkJump(*data, vm); err != nil {
			return err
		}
		if index < 0 {
			token, err := RandomToken(16)
			if err != nil {
				return err
			}
			vm.ID = token
		}
		item := Record{VM: vm}
		if index >= 0 && data.VMs[index].Address == vm.Address && data.VMs[index].Port == vm.Port {
			item.HostKey = data.VMs[index].HostKey
		}
		switch {
		case len(password) != 0:
			encrypted, err := s.encryptPassword(item, password)
			if err != nil {
				return err
			}
			item.EncryptedPassword = encrypted
		case index < 0 || data.VMs[index].Address != vm.Address || data.VMs[index].Port != vm.Port || data.VMs[index].Username != vm.Username || data.VMs[index].Auth != vm.Auth || data.VMs[index].Jump != vm.Jump:
			return &ValidationError{errors.New("새 VM을 등록하거나 SSH 접속 정보를 변경할 때는 SSH 비밀번호 또는 키를 입력하세요")}
		default:
			item.EncryptedPassword = data.VMs[index].EncryptedPassword
		}
		if index < 0 {
			data.VMs = append(data.VMs, item)
		} else {
			data.VMs[index] = item
		}
		data.addGroup(vm.Group)
		return nil
	})
	return vm, err
}

func (d *InventoryData) addGroup(name string) {
	if name != ungrouped && !slices.Contains(d.Groups, name) {
		d.Groups = append(d.Groups, name)
	}
}

// Edit changes how several VMs are described, all or none. It never changes their address or login.
func (s *Inventory) Edit(ids []string, change func(*VM) error) error {
	return s.update(func(data *InventoryData) error {
		for _, id := range ids {
			index := data.index(id)
			if index < 0 {
				return ErrNotFound
			}
			before := data.VMs[index].VM
			next := before
			if err := change(&next); err != nil {
				return err
			}
			next, err := next.Validate()
			if err != nil {
				return &ValidationError{fmt.Errorf("%s: %w", before.Alias, err)}
			}
			next.ID, next.Alias, next.Address, next.Port = before.ID, before.Alias, before.Address, before.Port
			next.Username, next.Auth, next.Jump, next.VPNAddress = before.Username, before.Auth, before.Jump, before.VPNAddress
			data.VMs[index].VM = next
			data.addGroup(next.Group)
		}
		return nil
	})
}

// Seal encrypts another secret with this inventory's key. Open needs the same context.
func (s *Inventory) Seal(context string, value []byte) ([]byte, error) {
	nonce := make([]byte, s.secret.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.secret.Seal(nonce, nonce, value, []byte(context)), nil
}

func (s *Inventory) Open(context string, sealed []byte) ([]byte, error) {
	size := s.secret.NonceSize()
	if len(sealed) < size {
		return nil, errors.New("저장된 비밀 값이 올바르지 않습니다")
	}
	return s.secret.Open(nil, sealed[:size], sealed[size:], []byte(context))
}

func (s *Inventory) Delete(id string) error {
	return s.update(func(data *InventoryData) error {
		index := data.index(id)
		if index < 0 {
			return ErrNotFound
		}
		if data.jumps(id) {
			return ErrJumpInUse
		}
		data.VMs = slices.Delete(data.VMs, index, index+1)
		return nil
	})
}

func (v Record) keyContext() []byte {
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
