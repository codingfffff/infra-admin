package main

import (
	"context"
	"fmt"
	"net"
	"testing"
)

func TestFailedCheckNetworkCause(t *testing.T) {
	if got := failedCheck(context.Background(), fmt.Errorf("dial: %w", &net.DNSError{IsNotFound: true})); got != "dns_failed" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if got := failedCheck(ctx, net.ErrClosed); got != "timeout" {
		t.Fatal(got)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	conn, err := net.Dial("tcp", addr)
	if err == nil {
		conn.Close()
		t.Fatal("unexpected connection")
	}
	if got := failedCheck(context.Background(), err); got != "refused" {
		t.Fatalf("%v: %s", err, got)
	}
}
