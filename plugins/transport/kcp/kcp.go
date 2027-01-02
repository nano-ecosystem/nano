// Package kcp implements the kcp-v1 stream profile: KCP, then verified
// TLS 1.3, then unmodified Nano framing. It does not validate source
// addresses before KCP setup. Use a network admission boundary.
package kcp

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport"
	"github.com/nano-ecosystem/nano/plugins/transport/internal/accept"
	udp "github.com/xtaci/kcp-go/v5"
)

// Transport implements cluster.Transport without importing Core.
type Transport struct{ transport.Server }

func configure(s *udp.UDPSession) {
	// UDPSession already splits each write at MSS (frg=0) and exposes a byte stream.
	s.SetWindowSize(128, 128)
	s.SetMtu(1200)
	s.SetNoDelay(1, 20, 2, 0)
}

// Listen accepts only streams that completed the versioned TLS handshake.
func (s Transport) Listen(addr string) (net.Listener, error) {
	cfg, err := s.TLS()
	if err != nil {
		return nil, err
	}
	ln, err := udp.ListenWithOptions(addr, nil, 0, 0)
	if err != nil {
		return nil, err
	}
	n, timeout, idle := s.Limits()
	return accept.New(ln.Addr(), n, timeout, ln.Close, func(context.Context) (*udp.UDPSession, error) {
		return ln.AcceptKCP()
	}, func(ctx context.Context, raw *udp.UDPSession) (net.Conn, error) {
		configure(raw)
		return handshake(ctx, tls.Server(&drain{Conn: raw}, cfg), idle)
	}), nil
}

// Dial establishes a new conversation. Use a new session after address changes.
func Dial(ctx context.Context, addr string, c transport.Client) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := c.TLS()
	if err != nil {
		return nil, err
	}
	_, timeout, idle := (transport.Server{}).Limits()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, transport.ErrProfile
	}
	raw, err := udp.DialWithOptions(net.JoinHostPort(ips[0], port), nil, 0, 0)
	if err != nil {
		return nil, err
	}
	configure(raw)
	return handshake(ctx, tls.Client(&drain{Conn: raw}, cfg), idle)
}

func handshake(ctx context.Context, c *tls.Conn, idle time.Duration) (net.Conn, error) {
	if err := c.HandshakeContext(ctx); err != nil {
		_ = c.NetConn().Close()
		return nil, err
	}
	raw := c.NetConn().(*drain)
	raw.enabled.Store(true)
	stream := &idleConn{Conn: c, idle: idle, expires: time.Now().Add(idle)}
	stream.timer = time.AfterFunc(idle, stream.expire)
	return stream, nil
}

// KCP has no FIN or native idle timeout. Inbound progress, not repeated
// local writes, keeps the peer alive. Keep caller deadlines independent.
type idleConn struct {
	net.Conn
	mu      sync.Mutex
	closed  bool
	timer   *time.Timer
	idle    time.Duration
	expires time.Time
}

func (c *idleConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		if !c.closed {
			c.expires = time.Now().Add(c.idle)
		}
		c.mu.Unlock()
	}
	return n, err
}

// Reset only on timer wakeup, not in the hot path. A read that made
// progress while expiry was pending takes precedence over that callback.
func (c *idleConn) expire() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if remaining := time.Until(c.expires); remaining > 0 {
		c.timer.Reset(remaining)
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.Conn.Close()
}

func (c *idleConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	c.closed = true
	c.timer.Stop()
	c.mu.Unlock()
	return c.Conn.Close()
}

// KCP discards queued writes on Close. Allow one bounded retransmission
// window after TLS close_notify, but never retain failed handshakes.
type drain struct {
	net.Conn
	enabled atomic.Bool
}

func (d *drain) Close() error {
	if !d.enabled.Load() {
		return d.Conn.Close()
	}
	_ = d.SetDeadline(time.Now())
	time.AfterFunc(time.Second, func() { _ = d.Conn.Close() })
	return nil
}

// kcp-go wraps its timeout. crypto/tls checks for net.Error directly
// when deciding whether a read is retryable, rather than unwrapping it.
func (d *drain) Read(b []byte) (int, error) {
	n, err := d.Conn.Read(b)
	var e net.Error
	if err != nil && errors.As(err, &e) && e.Timeout() {
		return n, os.ErrDeadlineExceeded
	}
	return n, err
}
