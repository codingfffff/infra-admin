package main

import (
	"context"
	"net"
	"net/http"
	"strings"
)

func (a *app) cliSession(r *http.Request) (loginSession, bool) {
	if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		return loginSession{}, false
	}
	token := bearer(r)
	if session, ok := a.findSession(token, true); ok {
		return session, true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() || r.Host != strings.TrimPrefix(a.localCLI.URL, "http://") ||
		!matchesToken(token, a.localCLI.Token) {
		return loginSession{}, false
	}
	return loginSession{ctx: context.Background(), cli: true}, true
}

func (a *app) requireCLI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := a.cliSession(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "CLI 인증이 필요합니다")
			return
		}
		next(w, withPrincipal(r, session))
	}
}
