package main

import (
	"errors"
	"log"
	"net/http"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

func (a *app) hostCandidates(w http.ResponseWriter, _ *http.Request) {
	entries, err := infra.ReadHostCandidates(envOr("SSHM_WEB_IMPORT_HOSTS_FILE", infra.HostsPath()))
	if err != nil {
		log.Print(err)
		writeError(w, http.StatusInternalServerError, "서버 컴퓨터의 hosts 파일을 읽을 수 없습니다")
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (a *app) allowHosts(w http.ResponseWriter, r *http.Request, write bool) bool {
	token := bearer(r)
	cliSession, cli := a.findSession(token, true)
	if cli {
		account, ok, err := a.account(cliSession.user)
		cli = err == nil && ok && account.Admin && !account.MustChange
	}
	if cli || matchesToken(token, a.hostsWriteToken) || (!write && matchesToken(token, a.hostsToken)) {
		return true
	}
	_, session, ok := a.session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "로그인 또는 동기화 설정을 확인하세요")
		return false
	}
	account, active, err := a.account(session.user)
	if err != nil {
		writeStoreError(w, err)
		return false
	}
	if !active || !account.Admin || account.MustChange {
		writeError(w, http.StatusForbidden, "관리자만 hosts를 관리할 수 있습니다")
		return false
	}
	if write && r.Header.Get("Origin") != a.requestOrigin(r) {
		writeError(w, http.StatusForbidden, "허용된 주소에서 요청하세요")
		return false
	}
	return true
}

func (a *app) hostsDocument(w http.ResponseWriter, r *http.Request) {
	if a.allowHosts(w, r, false) {
		doc, err := a.hostDocuments.Current()
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
	}
}

func (a *app) updateHostsDocument(w http.ResponseWriter, r *http.Request) {
	if !a.allowHosts(w, r, true) {
		return
	}
	var input infra.HostsDocument
	if err := readSizedJSON(w, r, &input, 512<<10); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc, err := a.hostDocuments.Update(input)
	switch {
	case errors.Is(err, infra.ErrHostsRevision):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeStoreError(w, err)
	default:
		actor := "hosts 동기화"
		if _, session, browser := a.session(r); browser {
			actor = session.user
		}
		a.record(actor, "hosts 수정", "관리 블록")
		writeJSON(w, http.StatusOK, doc)
	}
}
