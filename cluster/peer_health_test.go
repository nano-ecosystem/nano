package cluster

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/internal/env"
	"github.com/nano-ecosystem/nano/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
)

func TestHybridPartialPrefixDeadline(t *testing.T) {
	old := env.HandshakeTimeout
	env.HandshakeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { env.HandshakeTimeout = old })
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Node{}).dispatchHybridConn(server, newChanListener(server.LocalAddr()))
	}()
	if _, err := client.Write([]byte("GE")); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("expected server to close incomplete prefix: %v", err)
	}
	<-done
}

func TestReverseRPCToMissingSessionAndPoolDrain(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	edge := &Node{sessions: make(map[int64]*session.Session)}
	clusterpb.RegisterMemberServer(srv, edge)
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ln) }()
	defer func() { srv.Stop(); <-done }()
	client := newRPCClient()
	defer client.closePool()
	addr := ln.Addr().String()
	pool, err := client.getConnPool(addr)
	if err != nil {
		t.Fatal(err)
	}
	a := &acceptor{sid: 77, edgeAddr: addr, edgeClient: clusterpb.NewMemberClient(pool.Get())}
	for op, call := range map[string]func() error{
		"push":  func() error { return a.Push("update", []byte("data")) },
		"reply": func() error { return a.RespondMID(3, []byte("reply")) },
		"sync":  func() error { return a.Sync(7, map[string]any{"room": 1}) },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "session not found: 77") {
			t.Fatalf("%s: %v", op, err)
		}
	}
	if err := a.Kick("removed"); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if edge.findSession(77) != nil {
		t.Fatal("reverse RPC recreated a missing session")
	}
	client.closePool()
	for i := 0; i < len(pool.v); i++ {
		if got := pool.Get().GetState(); got != connectivity.Shutdown {
			t.Fatalf("pool retained %v connection", got)
		}
	}
	if _, err := client.getConnPool(addr); err == nil {
		t.Fatal("pool reopened during drain")
	}
	if err := a.Push("update", []byte("again")); err == nil {
		t.Fatal("closed client accepted a push")
	}
}
