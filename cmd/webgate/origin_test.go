package main

import "testing"

func TestPublicOriginForContainerAndNativeServer(t *testing.T) {
	const local = "http://127.0.0.1:8788"
	for _, value := range []string{local, "http://infra-admin.com", "https://infra.example.com"} {
		if got, err := parsePublicOrigin(value+"/", local); err != nil || got != value {
			t.Errorf("parsePublicOrigin(%q) = %q, %v; want %q", value, got, err, value)
		}
	}
	for _, value := range []string{"http://0.0.0.0:8788", "http://remote.example.com", "http://infra-admin.com:8788", "https://infra.example.com/path", "https://infra.example.com/?private=1", "https://user@infra.example.com"} {
		if _, err := parsePublicOrigin(value, local); err == nil {
			t.Errorf("parsePublicOrigin(%q) accepted an invalid public origin", value)
		}
	}
}
