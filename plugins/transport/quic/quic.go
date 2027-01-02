// Package quic implements quic-v1 over a single client-opened stream.
// It is not HTTP/3 or browser WebTransport.
package quic

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport"
	"github.com/nano-ecosystem/nano/plugins/transport/internal/accept"
	q "github.com/quic-go/quic-go"
)

// Transport implements cluster.Transport without importing Core.
type Transport struct{ transport.Server }

func options(s transport.Server) *q.Config {
	_, timeout, idle := s.Limits()
	return &q.Config{
		Versions:             []q.Version{q.Version1},
		HandshakeIdleTimeout: timeout, MaxIdleTimeout: idle,
		MaxIncomingStreams: 1, MaxIncomingUniStreams: -1,
		Allow0RTT: false, RequireStreamCreditRelease: true,
	}
}

// Listen validates source addresses and requires the first bidirectional stream.
func (s Transport) Listen(addr string) (net.Listener, error) {
	cfg, err := s.TLS()
	if err != nil {
		return nil, err
	}
	socket, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, err
	}
	tr := &q.Transport{Conn: socket, VerifySourceAddress: func(net.Addr) bool { return true }}
	ln, err := tr.Listen(cfg, options(s.Server))
	if err != nil {
		_ = tr.Close()
		_ = socket.Close()
		return nil, err
	}
	n, timeout, _ := s.Limits()
	return accept.New(ln.Addr(), n, timeout, func() error {
		return errors.Join(ln.Close(), tr.Close(), socket.Close())
	}, ln.Accept, func(ctx context.Context, c *q.Conn) (net.Conn, error) {
		stream, err := c.AcceptStream(ctx)
		if err != nil || stream.StreamID() != 0 {
			_ = c.CloseWithError(1, "expected first stream")
			return nil, transport.ErrProfile
		}
		return &conn{Stream: stream, owner: c}, nil
	}), nil
}

// Dial does not use early data. The first Nano write makes the stream visible.
func Dial(ctx context.Context, addr string, c transport.Client) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := c.TLS()
	if err != nil {
		return nil, err
	}
	opt := options(transport.Server{})
	opt.MaxIncomingStreams = -1
	ctx, cancel := context.WithTimeout(ctx, opt.HandshakeIdleTimeout)
	defer cancel()
	owner, err := q.DialAddr(ctx, addr, cfg, opt)
	if err != nil {
		return nil, err
	}
	stream, err := owner.OpenStreamSync(ctx)
	if err != nil {
		_ = owner.CloseWithError(1, "stream setup failed")
		return nil, err
	}
	return &conn{Stream: stream, owner: owner}, nil
}

type conn struct {
	*q.Stream
	owner  *q.Conn
	write  sync.Mutex
	closed atomic.Bool
}

func (c *conn) LocalAddr() net.Addr { return c.owner.LocalAddr() }

func (c *conn) RemoteAddr() net.Addr { return c.owner.RemoteAddr() }

func (c *conn) Write(b []byte) (int, error) {
	c.write.Lock()
	defer c.write.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	return c.Stream.Write(b)
}

// A connection close can discard frames that Write just queued. Send
// stream FIN first (not concurrently with Write), leaving the transport
// up to one second to flush a final Kick. An active writer must unblock.
func (c *conn) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return net.ErrClosed
	}
	if !c.write.TryLock() {
		return c.owner.CloseWithError(0, "")
	}
	defer c.write.Unlock()
	c.CancelRead(0)
	err := c.Stream.Close()
	time.AfterFunc(time.Second, func() { _ = c.owner.CloseWithError(0, "") })
	return err
}
