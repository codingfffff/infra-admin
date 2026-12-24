package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	maxFileSize   = 2 << 30 // also client_max_body_size in deploy/nginx.conf.template
	maxFolderList = 2000
	maxTasks      = 8
	taskLimit     = 20 * time.Second
	transferLimit = 2 * time.Hour
	stallLimit    = time.Minute // without progress from the browser or CLI
)

// sshTask is one SSH connection that serves one HTTP request.
type sshTask struct {
	ctx    context.Context // ends when access is revoked, an administrator ends it or the time is up
	client *ssh.Client
	vm     infra.VM
	status string // for the connection history
	ends   []func()
}

func (t *sshTask) close() {
	for _, end := range slices.Backward(t.ends) {
		end()
	}
}

// startTask connects to the VM of a request. A named channel is a transfer, which appears in the connection history.
func (a *app) startTask(w http.ResponseWriter, r *http.Request, channel string, limit time.Duration) (_ *sshTask, err error) {
	session := requestPrincipal(r)
	target, err := a.sshTarget(session, r.PathValue("id"), r.URL.Query().Get("network"))
	if err != nil {
		return nil, err
	}
	defer clear(target.password)
	task := &sshTask{vm: target.vm, status: "종료"}
	defer func() {
		if err != nil {
			task.close()
		}
	}()
	if a.tasks.Add(1) > maxTasks {
		a.tasks.Add(-1)
		return nil, &statusError{http.StatusTooManyRequests, "동시에 처리하는 파일 작업이 너무 많습니다. 잠시 후 다시 시도하세요"}
	}
	task.ends = append(task.ends, func() { a.tasks.Add(-1) })
	// The server's own limits are meant for short requests. Transfers renew these as they go.
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(time.Time{})
	_ = control.SetWriteDeadline(time.Now().Add(taskLimit + stallLimit))
	ctx, cancel := context.WithTimeout(session.ctx, limit)
	task.ctx = ctx
	task.ends = append(task.ends, cancel)
	if r.Method == http.MethodGet { // An upload must outlive its request to remove what it left behind.
		stop := context.AfterFunc(r.Context(), cancel)
		task.ends = append(task.ends, func() { stop() })
	}
	event := ""
	if channel != "" {
		if event, err = a.activity.start(task.vm.ID, task.vm.Alias, session.user, channel, cancel); err != nil {
			return nil, err
		}
		task.ends = append(task.ends, func() { a.activity.update(event, task.status, true) })
		if a.cluster != nil {
			task.ends = append(task.ends, a.cluster.watch(event, liveShell{session: session, vmID: task.vm.ID, cancel: cancel}))
		}
		if !a.mayConnect(session, task.vm.ID) {
			task.status = "권한 회수"
			return nil, &statusError{http.StatusForbidden, "이 서버에 접속할 권한이 없습니다"}
		}
	}
	client, conn, err := a.connectVM(ctx, task.vm, target.password, target.verify)
	if err != nil {
		task.status = "연결 실패"
		log.Printf("SSH 연결 실패: %s (%T)", task.vm.Alias, err)
		return nil, &statusError{http.StatusBadGateway, sshFailure(err)}
	}
	task.client = client
	if event != "" {
		a.activity.update(event, "접속 중", false)
	}
	_ = conn.SetDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() {
		if r.Method == http.MethodPut { // Leaves the time to clean up.
			time.Sleep(5 * time.Second)
		}
		_ = conn.Close()
	})
	task.ends = append(task.ends, func() { _ = client.Close() }, func() { stop() })
	return task, nil
}

func (t *sshTask) files() (*sftp.Client, error) {
	files, err := sftp.NewClient(t.client, sftp.UseConcurrentWrites(true))
	if err != nil {
		t.status = "연결 실패"
		return nil, &statusError{http.StatusBadGateway, "이 서버의 SSH 서비스가 파일 전송(SFTP)을 허용하지 않습니다"}
	}
	t.ends = append(t.ends, func() { _ = files.Close() })
	return files, nil
}

// fileError explains a failure on the VM without passing on its raw message.
func (t *sshTask) fileError(err error) error {
	var known *statusError
	switch {
	case errors.As(err, &known):
		return err
	case errors.Is(t.ctx.Err(), context.DeadlineExceeded):
		return &statusError{http.StatusGatewayTimeout, "서버가 제시간에 응답하지 않았습니다"}
	case errors.Is(err, os.ErrNotExist):
		return &statusError{http.StatusNotFound, "파일이나 폴더를 찾을 수 없습니다"}
	case errors.Is(err, os.ErrPermission):
		return &statusError{http.StatusForbidden, "SSH 계정 " + t.vm.Username + "에 이 위치의 권한이 없습니다"}
	}
	log.Printf("파일 작업 실패: %s: %v", t.vm.Alias, err)
	return &statusError{http.StatusBadGateway, "서버에서 파일 작업을 처리하지 못했습니다. 저장 공간과 권한을 확인하세요"}
}

type fileEntry struct {
	Name     string    `json:"name"`
	Kind     string    `json:"kind"` // dir, file or other
	Link     bool      `json:"link,omitempty"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

func fileKind(info os.FileInfo) string {
	switch {
	case info.IsDir():
		return "dir"
	case info.Mode().IsRegular():
		return "file"
	}
	return "other"
}

// listFiles shows one folder, the home folder unless a path is given.
func (a *app) listFiles(w http.ResponseWriter, r *http.Request) {
	task, err := a.startTask(w, r, "", taskLimit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer task.close()
	folder, entries, err := task.list(r.URL.Query().Get("path"))
	if err != nil {
		writeStoreError(w, task.fileError(err))
		return
	}
	more := len(entries) > maxFolderList
	writeJSON(w, http.StatusOK, struct {
		Path    string      `json:"path"`
		Entries []fileEntry `json:"entries"`
		More    bool        `json:"more"`
	}{folder, entries[:min(len(entries), maxFolderList)], more})
}

func (t *sshTask) list(folder string) (string, []fileEntry, error) {
	files, err := t.files()
	if err != nil {
		return "", nil, err
	}
	if folder, err = files.RealPath(cmp.Or(folder, ".")); err != nil {
		return "", nil, err
	}
	infos, err := files.ReadDirContext(t.ctx, folder)
	if err != nil {
		return "", nil, err
	}
	entries := make([]fileEntry, 0, len(infos))
	links := 0
	for _, info := range infos {
		entry := fileEntry{Name: info.Name(), Link: info.Mode()&os.ModeSymlink != 0}
		if entry.Link && links < 200 { // Each link costs a round trip.
			links++
			if target, err := files.Stat(path.Join(folder, info.Name())); err == nil {
				info = target
			}
		}
		entry.Kind, entry.Size, entry.Modified = fileKind(info), info.Size(), info.ModTime().UTC()
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b fileEntry) int {
		if (a.Kind == "dir") != (b.Kind == "dir") {
			if a.Kind == "dir" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return folder, entries, nil
}

// pacedWriter renews the write deadline while data moves, and stops after left bytes unless left is negative.
type pacedWriter struct {
	w       http.ResponseWriter
	control *http.ResponseController
	left    int64
}

var errFileGrew = errors.New("the file grew during the download")

func (p *pacedWriter) Write(data []byte) (int, error) {
	grew := p.left >= 0 && int64(len(data)) > p.left
	if grew {
		data = data[:p.left]
	}
	_ = p.control.SetWriteDeadline(time.Now().Add(stallLimit))
	n, err := p.w.Write(data)
	if p.left >= 0 {
		p.left -= int64(n)
	}
	if err == nil && grew {
		err = errFileGrew
	}
	return n, err
}

func (a *app) downloadFile(w http.ResponseWriter, r *http.Request) {
	task, err := a.startTask(w, r, "파일 내려받기", transferLimit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	defer task.close()
	file, name, size, err := task.open(r.URL.Query().Get("path"))
	if err != nil {
		task.status = "전송 실패"
		writeStoreError(w, task.fileError(err))
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	output := &pacedWriter{w: w, control: http.NewResponseController(w), left: -1}
	if size > 0 { // Files such as those in /proc report no size but have content.
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		output.left = size
	}
	n, err := file.WriteTo(output)
	if err != nil && !errors.Is(err, errFileGrew) || output.left > 0 {
		task.status = "전송 실패"
		log.Printf("파일 내려받기 실패: %s: %v", task.vm.Alias, err)
		a.record(requestPrincipal(r).user, "파일 내려받기 실패", task.vm.Alias+": "+name)
		panic(http.ErrAbortHandler) // The status is already sent, so only a broken connection tells the client.
	}
	a.record(requestPrincipal(r).user, "파일 내려받기", fmt.Sprintf("%s: %s (%s)", task.vm.Alias, name, managed.SizeText(uint64(n))))
}

func (t *sshTask) open(name string) (*sftp.File, string, int64, error) {
	files, err := t.files()
	if err != nil {
		return nil, "", 0, err
	}
	if name, err = files.RealPath(cmp.Or(name, ".")); err != nil {
		return nil, "", 0, err
	}
	info, err := files.Stat(name)
	if err != nil {
		return nil, "", 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", 0, &statusError{http.StatusBadRequest, "파일만 내려받을 수 있습니다. 폴더는 압축한 뒤 내려받으세요"}
	}
	file, err := files.Open(name)
	return file, name, info.Size(), err
}

// pacedReader renews the read deadline while data arrives, and stops when the task ends.
type pacedReader struct {
	ctx     context.Context
	body    io.Reader
	control *http.ResponseController
}

func (p pacedReader) Read(data []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	_ = p.control.SetReadDeadline(time.Now().Add(stallLimit))
	return p.body.Read(data)
}

func (a *app) uploadFile(w http.ResponseWriter, r *http.Request) {
	control := http.NewResponseController(w)
	refuse := func(err error) {
		// Taking in the rest of a small file lets the browser read the reason instead of a broken connection.
		_ = control.SetReadDeadline(time.Now().Add(10 * time.Second))
		_ = control.SetWriteDeadline(time.Now().Add(stallLimit))
		_, _ = io.CopyN(io.Discard, r.Body, 8<<20)
		writeStoreError(w, err)
	}
	if r.ContentLength > maxFileSize {
		refuse(&statusError{http.StatusRequestEntityTooLarge, "파일은 2GB까지 올릴 수 있습니다"})
		return
	}
	task, err := a.startTask(w, r, "파일 올리기", transferLimit)
	if err != nil {
		refuse(err)
		return
	}
	defer task.close()
	wake := context.AfterFunc(task.ctx, func() { _ = control.SetReadDeadline(time.Now()) })
	defer wake()
	query := r.URL.Query()
	body := pacedReader{task.ctx, http.MaxBytesReader(w, r.Body, maxFileSize), control}
	name, size, err := task.save(query.Get("path"), query.Get("name"), query.Get("overwrite") == "1", body, r.ContentLength)
	if err != nil {
		task.status = "전송 실패"
		refuse(task.fileError(err))
		return
	}
	_ = control.SetReadDeadline(time.Time{})
	_ = control.SetWriteDeadline(time.Now().Add(stallLimit))
	a.record(requestPrincipal(r).user, "파일 올리기", fmt.Sprintf("%s: %s (%s)", task.vm.Alias, name, managed.SizeText(uint64(size))))
	writeJSON(w, http.StatusCreated, map[string]string{"path": name})
}

// save writes to a temporary file next to the target and renames it at the end, so a broken upload never leaves half a file
// under the real name. When name is an existing folder the file goes into it as inside.
func (t *sshTask) save(name, inside string, overwrite bool, body io.Reader, size int64) (string, int64, error) {
	files, err := t.files()
	if err != nil {
		return "", 0, err
	}
	name = cmp.Or(name, ".")
	info, err := files.Stat(name)
	if err == nil && info.IsDir() && validFileName(inside) {
		name = path.Join(name, inside)
		info, err = files.Stat(name)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", 0, err
	}
	exists := err == nil
	switch {
	case exists && info.IsDir():
		return "", 0, &statusError{http.StatusConflict, "같은 이름의 폴더가 있습니다"}
	case exists && !info.Mode().IsRegular():
		return "", 0, &statusError{http.StatusConflict, "일반 파일이 아니어서 바꿀 수 없습니다"}
	case exists && !overwrite:
		return "", 0, &statusError{http.StatusConflict, "같은 이름의 파일이 있습니다"}
	case exists:
		if name, err = followLinks(files, name); err != nil {
			return "", 0, err
		}
	default:
		if !validFileName(path.Base(name)) || strings.HasSuffix(name, "/") {
			return "", 0, &statusError{http.StatusBadRequest, "저장할 폴더와 파일 이름을 확인하세요"}
		}
		folder, err := files.RealPath(path.Dir(name))
		if err != nil {
			return "", 0, err
		}
		name = path.Join(folder, path.Base(name))
	}
	if _, ok := files.HasExtension("posix-rename@openssh.com"); exists && !ok {
		return "", 0, &statusError{http.StatusConflict, "이 서버는 파일 바꾸기를 지원하지 않습니다. 다른 이름으로 올리세요"}
	}
	token, err := infra.RandomToken(6)
	if err != nil {
		return "", 0, err
	}
	temporary := path.Join(path.Dir(name), ".infra-upload-"+token)
	file, err := files.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return "", 0, err
	}
	var written int64
	if exists {
		err = keepOwner(file, info)
	}
	if err == nil {
		written, err = file.ReadFromWithConcurrency(body, 16)
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			err = &statusError{http.StatusRequestEntityTooLarge, "파일은 2GB까지 올릴 수 있습니다"}
		} else if err == nil && size >= 0 && written != size {
			err = io.ErrUnexpectedEOF
		}
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		if exists {
			err = files.PosixRename(temporary, name)
		} else {
			err = files.Rename(temporary, name) // Refuses to replace a file that appeared meanwhile.
		}
	}
	if err != nil {
		if removing := files.Remove(temporary); removing != nil {
			log.Printf("올리던 임시 파일을 지우지 못했습니다: %s: %s", t.vm.Alias, temporary)
		}
		return "", 0, err
	}
	return name, written, nil
}

// followLinks finds the file that a link names, so that a replacement does not turn the link into a file.
// OpenSSH resolves links in RealPath, other servers may not.
func followLinks(files *sftp.Client, name string) (string, error) {
	for range 10 {
		var err error
		if name, err = files.RealPath(name); err != nil {
			return "", err
		}
		info, err := files.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return name, err
		}
		target, err := files.ReadLink(name)
		if err != nil {
			return "", err
		}
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(name), target)
		}
		name = target
	}
	return "", errors.New("too many links")
}

func validFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00") && len(name) <= 255
}

// keepOwner gives the replacement the owner and permissions of the file it replaces.
func keepOwner(file *sftp.File, old os.FileInfo) error {
	now, err := file.Stat()
	if err != nil {
		return err
	}
	before, ok := old.Sys().(*sftp.FileStat)
	after, known := now.Sys().(*sftp.FileStat)
	if ok && known && (before.UID != after.UID || before.GID != after.GID) {
		if err := file.Chown(int(before.UID), int(before.GID)); err != nil {
			return &statusError{http.StatusForbidden, "소유자가 다른 파일은 바꿀 수 없습니다. 다른 이름으로 올리거나 터미널을 사용하세요"}
		}
	}
	return file.Chmod(old.Mode().Perm())
}
