package managed

import (
	"context"
	"net"
	"testing"
)

func TestLocalDomainWithExplicitPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	url, err := VerifyURL("http://INFRA-ADMIN.COM:" + port)
	if err != nil || url != "http://infra-admin.com:"+port {
		t.Fatalf("local address = %q, %v", url, err)
	}
	connection, err := dialLocal(context.Background(), "tcp", "infra-admin.com:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if got := connection.RemoteAddr().String(); got != listener.Addr().String() {
		t.Fatalf("CLI connected to %s instead of %s", got, listener.Addr())
	}
}
