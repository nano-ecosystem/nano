package kcp

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport"
	udp "github.com/xtaci/kcp-go/v5"
)

// Wait for an actual negotiation to start, then cancel the client.
// The raw peer never completes TLS and must not block listener shutdown.
func TestCancelHandshake(t *testing.T) {
	ln, err := udp.ListenWithOptions("127.0.0.1:0", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		c, e := Dial(ctx, ln.Addr().String(), transport.Client{ServerName: "nano.test"})
		if c != nil {
			_ = c.Close()
		}
		result <- e
	}()
	_ = ln.SetReadDeadline(time.Now().Add(time.Second))
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	var header [5]byte
	if _, err = io.ReadFull(c, header[:]); err != nil || header[0] != 22 {
		t.Fatalf("expected TLS, got %v: %v", header, err)
	}
	cancel()
	select {
	case err = <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("stalled handshake")
	}
}

func TestALPNAndAddresses(t *testing.T) {
	cfg := transport.Client{ServerName: "nano.test"}
	for _, addr := range []string{"no-port", "127.0.0.1:99999"} {
		if c, err := Dial(t.Context(), addr, cfg); err == nil {
			_ = c.Close()
			t.Fatal(addr)
		}
	}
	if c, err := (Transport{}).Listen("not-a-port"); err == nil {
		_ = c.Close()
		t.Fatal("missing certificate")
	}
	tc, err := cfg.TLS()
	if err != nil {
		t.Fatal(err)
	}
	if tc.MinVersion != tls.VersionTLS13 || tc.MaxVersion != tls.VersionTLS13 || tc.InsecureSkipVerify || tc.VerifyConnection(tls.ConnectionState{}) == nil {
		t.Fatal("invalid TLS policy")
	}
	if _, err = Dial(t.Context(), net.JoinHostPort("localhost", "0"), transport.Client{}); !errors.Is(err, transport.ErrProfile) {
		t.Fatal(err)
	}
}

// Simulate an expired callback racing a successful Read that already
// extended the inactivity deadline. The stale callback must not evict it.
func TestStaleIdleTimer(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	c := &idleConn{Conn: a, idle: time.Minute, expires: time.Now().Add(time.Minute)}
	c.timer = time.AfterFunc(time.Minute, c.expire)
	defer func() { _ = c.Close() }()
	c.expire()
	if err := a.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}
