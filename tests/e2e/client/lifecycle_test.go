package client

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nano-ecosystem/nano/internal/framing"
	"github.com/nano-ecosystem/nano/internal/message"
	"github.com/nano-ecosystem/nano/internal/packet"
)

// loopbackPeer gives the test control over reply order, truncation and EOF.
func loopbackPeer(t *testing.T, ctx context.Context, network string) (*Client, frameTransport) {
	t.Helper()
	deadline, _ := ctx.Deadline()
	var c *Client
	var peer frameTransport
	if network == "tcp" {
		ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		if err := ln.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		c, err = DialTCP(ctx, ln.Addr().String(), WithSkipHandshake())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		peer = &tcpTransport{conn: conn}
	} else {
		accepted := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err == nil {
				accepted <- conn
			}
		}))
		t.Cleanup(srv.Close)
		var err error
		c, err = DialWS(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), WithSkipHandshake())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		select {
		case conn := <-accepted:
			t.Cleanup(func() { _ = conn.Close() })
			if err := conn.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			if err := conn.SetWriteDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			peer = &wsTransport{conn: conn}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	return c, peer
}

func TestRequestLifetime(t *testing.T) {
	for _, network := range []string{"tcp", "ws"} {
		t.Run(network, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c, peer := loopbackPeer(t, ctx, network)
			decoder := framing.NewDecoder()
			wire := newWireCodec()
			// Each request is observed on the peer before launching the next.
			// Multiple requests remain in flight until we send their replies.
			request := func(callCtx context.Context, label string) (uint64, <-chan error) {
				t.Helper()
				done := make(chan error, 1)
				go func() {
					var got []byte
					err := c.Request(callCtx, "echo", []byte(label), &got)
					if err == nil && string(got) != label {
						err = errors.New("reply delivered to wrong request")
					}
					done <- err
				}()
				for {
					b, err := peer.readChunk(make([]byte, 128))
					if err != nil {
						t.Fatal(err)
					}
					pkts, err := decoder.Decode(b)
					if err != nil {
						t.Fatal(err)
					}
					if len(pkts) == 0 {
						continue
					}
					m, err := wire.decode(pkts[0].Data)
					if err != nil || m.Type != message.Request || m.Route != "echo" || string(m.Data) != label {
						t.Fatalf("request: %v, %v", m, err)
					}
					return m.ID, done
				}
			}
			reply := func(id uint64, label string) {
				t.Helper()
				data, err := wire.encode(&message.Message{Type: message.Response, ID: id, Data: []byte(label)})
				if err != nil {
					t.Fatal(err)
				}
				b, err := framing.Encode(packet.Data, data)
				if err != nil {
					t.Fatal(err)
				}
				if err := peer.writeFrame(b); err != nil {
					t.Fatal(err)
				}
			}
			pending := func(want int) {
				t.Helper()
				c.respMu.Lock()
				defer c.respMu.Unlock()
				if len(c.responses) != want {
					t.Fatalf("pending requests: got %d, want %d", len(c.responses), want)
				}
			}
			short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
			defer stop()
			late, expired := request(short, "expired")
			if err := <-expired; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timeout: %v", err)
			}
			pending(0)
			a, first := request(ctx, "first")
			b, second := request(ctx, "second")
			pending(2)
			reply(late, "stale")
			reply(b, "second")
			if err := <-second; err != nil {
				t.Fatal(err)
			}
			pending(1)
			reply(b, "second")
			reply(a, "first")
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			if c.UnmatchedResponses() != 2 {
				t.Fatal("missed late or duplicate response")
			}
			_, lost := request(ctx, "lost")
			if err := peer.writeFrame([]byte{byte(packet.Data), 0, 0, 3, byte(message.Response) << 1}); err != nil {
				t.Fatal(err)
			}
			if err := peer.close(); err != nil {
				t.Fatal(err)
			}
			if err := <-lost; !errors.Is(err, ErrClosed) {
				t.Fatalf("disconnect: %v", err)
			}
			if err := c.WaitClosed(ctx); err != nil {
				t.Fatal(err)
			}
			pending(0)
		})
	}
}
