package main

import (
	"bytes"
	"context"
	"log"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestTraceColdRPC(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info.FullMethod == clusterpb.Member_HandleRequest_FullMethodName {
			requests.Add(1)
		}
		return handler(ctx, req)
	}))
	clusterpb.RegisterMemberServer(srv, &clusterpb.UnimplementedMemberServer{})
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()

	var buf bytes.Buffer
	opts := traceOptions(log.New(&buf, "", 0))
	ready := make(chan struct{})
	opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ready:
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		}
	}))
	addr := ln.Addr().String()
	cc, err := grpc.NewClient(addr, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cc.Close() }()
	peer := clusterpb.NewMemberClient(cc)
	// Hold the transport until the first RPC deadline. It must not reach the server.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = peer.HandleRequest(ctx, &clusterpb.RequestMessage{Id: 2, Data: []byte("private")})
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatal(err)
	}
	for _, part := range []string{"target=" + addr, "mid=2", "before=IDLE", "header=none", "code=DeadlineExceeded", "elapsed="} {
		if !strings.Contains(buf.String(), part) {
			t.Fatalf("missing %q in %s", part, buf.String())
		}
	}
	close(ready)
	ctx2, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	_, err = peer.HandleResponse(ctx2, &clusterpb.ResponseMessage{Id: 3, Data: []byte("private")})
	if status.Code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("expired request was delivered after the dial resumed")
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "mid=3") || !strings.Contains(lines[1], "code=Unimplemented") || strings.Contains(lines[1], "header=none") || strings.Contains(buf.String(), "private") {
		t.Fatalf("expected a new reverse call with headers, no replay or payload: %s", buf.String())
	}
}
