package transport_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport"
)

// relay changes only the datagram path. Neither endpoint is told to
// retry the application write. Never listen on an external interface.
type relay struct {
	addr      string
	ready     atomic.Bool
	dropped   atomic.Bool
	reordered atomic.Bool
	rebound   atomic.Bool
}

func impaired(t *testing.T, target string, rebind bool) *relay {
	t.Helper()
	listen := func() *net.UDPConn {
		c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	front, alternate := listen(), listen()
	upstream, e := net.ResolveUDPAddr("udp4", target)
	if e != nil {
		t.Fatal(e)
	}
	r := &relay{addr: front.LocalAddr().String()}
	var group sync.WaitGroup
	var client atomic.Pointer[net.UDPAddr]
	group.Go(func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := alternate.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if from.String() == target && client.Load() != nil {
				r.rebound.Store(true)
				_, _ = front.WriteToUDP(buf[:n], client.Load())
			}
		}
	})
	group.Go(func() {
		buf := make([]byte, 65535)
		var saved []byte
		for {
			n, from, err := front.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if from.String() == target {
				if client.Load() != nil {
					_, _ = front.WriteToUDP(buf[:n], client.Load())
				}
				continue
			}
			if !client.CompareAndSwap(nil, from) && client.Load().String() != from.String() {
				continue
			}
			socket := front
			if r.ready.Load() {
				if rebind {
					socket = alternate
				}
				if n > 500 {
					if !r.dropped.Swap(true) {
						continue
					}
					if saved == nil && !r.reordered.Load() {
						saved = bytes.Clone(buf[:n])
						continue
					}
				}
			}
			_, _ = socket.WriteToUDP(buf[:n], upstream)
			if saved != nil {
				r.reordered.Store(true)
				_, _ = socket.WriteToUDP(saved, upstream)
				saved = nil
			}
		}
	})
	t.Cleanup(func() { _ = front.Close(); _ = alternate.Close(); group.Wait() })
	return r
}

func TestDatagramFaults(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		cfg, client := creds(t, false)
		ln, err := server(cfg)("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		rebind := t.Name() == "TestDatagramFaults/quic"
		r := impaired(t, ln.Addr().String(), rebind)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		c, err := dial(ctx, r.addr, client)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		end, _ := ctx.Deadline()
		_ = c.SetDeadline(end)
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		s, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		_ = s.SetDeadline(end)
		if _, err = io.ReadFull(s, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		r.ready.Store(true)
		payload := bytes.Repeat([]byte("multiple fragments"), 1400)
		data := make([]byte, len(payload))
		if _, err = c.Write(payload); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(s, data); err != nil || !bytes.Equal(data, payload) {
			t.Fatalf("recovery: %v", err)
		}
		if !r.dropped.Load() || !r.reordered.Load() {
			t.Fatal("fault injection incomplete")
		}
		if _, err = s.Write([]byte("ack")); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(c, data[:3]); err != nil || string(data[:3]) != "ack" {
			t.Fatalf("reply: %v", err)
		}
		if r.rebound.Load() != rebind {
			t.Fatal("did not exercise the expected return path")
		}
	})
}
