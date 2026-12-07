package main

import (
	"net/http/httptest"
	"testing"
)

func TestPublicOriginForContainerAndNativeServer(t *testing.T) {
	const local = "http://127.0.0.1:8788"
	for _, value := range []string{local, "http://infra-admin.com", "http://infra-admin.com:8788", "https://infra.example.com"} {
		if got, err := parsePublicOrigin(value+"/", local); err != nil || got != value {
			t.Errorf("parsePublicOrigin(%q) = %q, %v; want %q", value, got, err, value)
		}
	}
	for _, value := range []string{"http://0.0.0.0:8788", "http://remote.example.com", "https://infra.example.com/path", "https://infra.example.com/?private=1", "https://user@infra.example.com"} {
		if _, err := parsePublicOrigin(value, local); err == nil {
			t.Errorf("parsePublicOrigin(%q) accepted an invalid public origin", value)
		}
	}
}

func TestMacLocalDomainReusesWebListener(t *testing.T) {
	t.Setenv("SSHM_WEB_LOCAL_DOMAIN", "infra-admin.com")
	const port = "18788"
	alias, extraListener, err := setupLocalDomain(port, true, "darwin")
	if extraListener != nil {
		defer extraListener.Close()
	}
	if err != nil || extraListener != nil || alias != "http://infra-admin.com:"+port {
		t.Fatalf("macOS alias must reuse the primary web listener: alias=%q, extra listener=%v, error=%v", alias, extraListener, err)
	}
	a := &app{origin: "http://127.0.0.1:" + port, localOrigin: alias}
	for _, url := range []string{a.origin, alias} {
		if got := a.requestOrigin(httptest.NewRequest("GET", url+"/", nil)); got != url {
			t.Errorf("request origin = %q; want %q", got, url)
		}
	}
	if got := a.requestOrigin(httptest.NewRequest("GET", "http://infra-admin.com/", nil)); got != "" {
		t.Errorf("unexpected portless origin: %q", got)
	}
}
