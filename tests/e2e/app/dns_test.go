//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"golang.org/x/net/dns/dnsmessage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// A private resolver returns loopback for A and no AAAA. Only service
// config TXT queries stall. Do not change the process or host resolver.
func stalledTXT(t *testing.T, release <-chan struct{}) (string, *atomic.Int32) {
	t.Helper()
	dns, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var txt atomic.Int32
	done := make(chan struct{})
	t.Cleanup(func() { _ = dns.Close(); <-done })
	go func() {
		defer close(done)
		var wire [1500]byte
		for {
			n, addr, err := dns.ReadFrom(wire[:])
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(wire[:n]) != nil || len(msg.Questions) != 1 {
				continue
			}
			q := msg.Questions[0]
			if q.Type == dnsmessage.TypeTXT && q.Name.String() == "_grpc_config.room-1.test." {
				txt.Add(1)
				<-release
			}
			reply := dnsmessage.Message{Header: dnsmessage.Header{ID: msg.ID, Response: true, Authoritative: true}, Questions: msg.Questions}
			if q.Name.String() == "room-1.test." && q.Type == dnsmessage.TypeA {
				reply.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 1},
					Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				}}
			}
			out, err := reply.Pack()
			if err != nil {
				t.Error(err)
				return
			}
			if _, err = dns.WriteTo(out, addr); err != nil {
				return
			}
		}
	}()
	return dns.LocalAddr().String(), &txt
}

type dnsRoom struct {
	clusterpb.UnimplementedMemberServer
	calls atomic.Int32
}

func (r *dnsRoom) HandleRequest(context.Context, *clusterpb.RequestMessage) (*clusterpb.MemberHandleResponse, error) {
	r.calls.Add(1)
	return &clusterpb.MemberHandleResponse{}, nil
}

func TestChaosColdDNS(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	room := new(dnsRoom)
	srv := grpc.NewServer()
	clusterpb.RegisterMemberServer(srv, room)
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()
	for _, tc := range []struct {
		name    string
		fixture bool
	}{{"default", false}, {"compose", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.fixture && strings.EqualFold(os.Getenv("GRPC_ENABLE_TXT_SERVICE_CONFIG"), "false") {
				t.Skip("the process disabled grpc-go TXT lookups")
			}
			before := room.calls.Load()
			release := make(chan struct{})
			addr, txt := stalledTXT(t, release)
			var buf bytes.Buffer
			logger := log.New(&buf, "", 0)
			opts := chaosOptions(logger, true, tc.fixture)
			opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithNoProxy())
			cc, err := grpc.NewClient("dns://"+addr+"/room-1.test.:"+port, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cc.Close() }()
			defer close(release)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err = clusterpb.NewMemberClient(cc).HandleRequest(ctx, &clusterpb.RequestMessage{Id: 2, Route: "room.Compute"})
			t.Logf("TXT=%d calls=%d %s", txt.Load(), room.calls.Load(), buf.String())
			if !strings.Contains(buf.String(), "before=IDLE") || !strings.Contains(buf.String(), "mid=2") {
				t.Fatal("not a traced cold call")
			}
			noHeader := strings.Contains(buf.String(), "header=none")
			if tc.fixture {
				if err != nil || noHeader || txt.Load() != 0 || room.calls.Load() != before+1 {
					t.Fatalf("expected one cold delivery without TXT, got %v", err)
				}
			} else if status.Code(err) != codes.DeadlineExceeded || !noHeader || txt.Load() == 0 || room.calls.Load() != before {
				t.Fatalf("expected cold timeout before transport selection, got %v", err)
			}
		})
	}
}
