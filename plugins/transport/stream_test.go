package transport_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport"
	"github.com/nano-ecosystem/nano/plugins/transport/kcp"
	"github.com/nano-ecosystem/nano/plugins/transport/quic"
)

type listenFunc func(string) (net.Listener, error)
type dialFunc func(context.Context, string, transport.Client) (net.Conn, error)

func profiles(t *testing.T, test func(*testing.T, func(transport.Server) listenFunc, dialFunc)) {
	t.Helper()
	t.Run("kcp", func(t *testing.T) {
		test(t, func(cfg transport.Server) listenFunc { return kcp.Transport{Server: cfg}.Listen }, kcp.Dial)
	})
	t.Run("quic", func(t *testing.T) {
		test(t, func(cfg transport.Server) listenFunc { return quic.Transport{Server: cfg}.Listen }, quic.Dial)
	})
}

func creds(t testing.TB, expired bool) (transport.Server, transport.Client) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(time.Hour)
	if expired {
		end = time.Now().Add(-time.Minute)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "nano.test"}, DNSNames: []string{"nano.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: end, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := func(name, kind string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg := transport.Server{CertFile: file("leaf.pem", "CERTIFICATE", der), KeyFile: file("key.pem", "PRIVATE KEY", priv), MaxPending: 2, HandshakeTimeout: 2 * time.Second}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return cfg, transport.Client{Roots: roots, ServerName: "nano.test"}
}

func TestSecureStreams(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		cfg, client := creds(t, false)
		ln, err := server(cfg)("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		addr := ln.Addr().String()
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		c, err := dial(ctx, addr, client)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if err = c.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Fatal(err)
		}
		payload := bytes.Repeat([]byte("ordered transport"), 3500)
		done := make(chan error, 1)
		go func() {
			s, e := ln.Accept()
			if e != nil {
				done <- e
				return
			}
			defer func() { _ = s.Close() }()
			if s.LocalAddr() == nil || s.RemoteAddr() == nil {
				done <- errors.New("missing address")
				return
			}
			_ = s.SetDeadline(time.Now().Add(4 * time.Second))
			b := make([]byte, len(payload))
			if _, e = io.ReadFull(s, b); e == nil {
				_, e = s.Write(b)
				if e == nil {
					_, e = io.ReadFull(s, b[:1])
				}
			}
			done <- e
		}()
		for _, p := range [][]byte{payload[:1], payload[1:13], payload[13:]} {
			if n, e := c.Write(p); e != nil || n != len(p) {
				t.Fatalf("write %d: %v", n, e)
			}
		}
		b := make([]byte, len(payload))
		if _, e := io.ReadFull(c, b); e != nil || !bytes.Equal(payload, b) {
			t.Fatalf("round trip: %v", e)
		}
		if _, err = c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		if err = ln.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = ln.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("accept after close: %v", err)
		}
	})
}

func TestReject(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		for _, bad := range []transport.Server{{}, {CertFile: "missing"}, {CertFile: "none", KeyFile: "none"}, {MaxPending: -1}} {
			if ln, e := server(bad)("127.0.0.1:0"); e == nil {
				_ = ln.Close()
				t.Fatal("accepted bad credentials")
			}
		}
		for _, which := range []string{"name", "root", "expired", "empty", "cancel"} {
			t.Run(which, func(t *testing.T) {
				cfg, client := creds(t, which == "expired")
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				switch which {
				case "name":
					client.ServerName = "another.test"
				case "root":
					client.Roots = x509.NewCertPool()
				case "empty":
					client.ServerName = ""
				case "cancel":
					cancel()
				}
				ln, e := server(cfg)("127.0.0.1:0")
				if e != nil {
					t.Fatal(e)
				}
				defer func() { _ = ln.Close() }()
				c, e := dial(ctx, ln.Addr().String(), client)
				if e == nil {
					_ = c.Close()
					t.Fatal("unexpected secure connection")
				}
				if which == "cancel" && !errors.Is(e, context.Canceled) {
					t.Fatalf("cancellation: %v", e)
				}
				if which == "empty" && !errors.Is(e, transport.ErrProfile) {
					t.Fatalf("missing name: %v", e)
				}
				if which == "name" || which == "expired" || which == "root" {
					var name x509.HostnameError
					var root x509.UnknownAuthorityError
					var expiry x509.CertificateInvalidError
					if !errors.As(e, &name) && !errors.As(e, &root) && !errors.As(e, &expiry) {
						t.Fatalf("not a verification failure: %v", e)
					}
				}
			})
		}
	})
}

func TestFinalWrite(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		cfg, client := creds(t, false)
		ln, err := server(cfg)("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c, err := dial(ctx, ln.Addr().String(), client)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err = c.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		s, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = s.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err = io.ReadFull(s, make([]byte, 5)); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Write([]byte("last")); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 4)
		if _, err = io.ReadFull(c, b); err != nil || string(b) != "last" {
			t.Fatalf("lost last write: %q %v", b, err)
		}
	})
}

func TestReadDeadline(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		cfg, client := creds(t, false)
		ln, err := server(cfg)("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		c, err := dial(ctx, ln.Addr().String(), client)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err = c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		s, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		buf := make([]byte, 1)
		_ = s.SetReadDeadline(time.Now().Add(time.Second))
		if _, err = io.ReadFull(s, buf); err != nil {
			t.Fatal(err)
		}
		_ = s.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		var timeout net.Error
		if _, err = s.Read(buf); !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatalf("read deadline: %v", err)
		}
		_ = s.SetReadDeadline(time.Now().Add(time.Second))
		if _, err = c.Write([]byte{2}); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(s, buf); err != nil || buf[0] != 2 {
			t.Fatalf("read after timeout: %v", err)
		}
	})
}

func TestKCPIdle(t *testing.T) {
	cfg, client := creds(t, false)
	cfg.IdleTimeout = 120 * time.Millisecond
	ln, err := (kcp.Transport{Server: cfg}).Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	c, err := kcp.Dial(t.Context(), ln.Addr().String(), client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.SetReadDeadline(time.Now().Add(2 * time.Second))
	start := time.Now()
	_, err = s.Read(make([]byte, 1))
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("idle peer: %v", err)
	}
}

// A peer that stops reading must not retain an active writer on shutdown.
func TestInterruptBlockedWriter(t *testing.T) {
	profiles(t, func(t *testing.T, server func(transport.Server) listenFunc, dial dialFunc) {
		cfg, client := creds(t, false)
		ln, err := server(cfg)("127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		c, err := dial(t.Context(), ln.Addr().String(), client)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		s, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		_ = s.SetWriteDeadline(time.Now().Add(5 * time.Second))
		result := make(chan error, 1)
		go func() {
			buf := make([]byte, 32768)
			for range 1024 {
				if _, e := s.Write(buf); e != nil {
					result <- e
					return
				}
			}
			result <- nil
		}()
		select {
		case e := <-result:
			t.Fatalf("no backpressure: %v", e)
		case <-time.After(100 * time.Millisecond):
		}
		start := time.Now()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if e := <-result; e == nil || time.Since(start) > time.Second {
			t.Fatalf("failed to interrupt writer: %v", e)
		}
		if _, err := s.Write([]byte("late")); err == nil {
			t.Fatal("write after close")
		}
	})
}

func TestLimits(t *testing.T) {
	s, _ := creds(t, false)
	if n, h, idle := (transport.Server{}).Limits(); n != 32 || h != 5*time.Second || idle != time.Minute {
		t.Fatalf("unexpected defaults: %d %v %v", n, h, idle)
	}
	for _, bad := range []transport.Server{
		{MaxPending: -1}, {MaxPending: 1025}, {HandshakeTimeout: -1}, {IdleTimeout: -1},
	} {
		bad.CertFile, bad.KeyFile = s.CertFile, s.KeyFile
		if _, err := bad.TLS(); !errors.Is(err, transport.ErrProfile) {
			t.Fatalf("accepted invalid limits: %v", err)
		}
	}
}

// A completed QUIC handshake without a first write cannot monopolize a slot.
func TestQUICFirstStreamTimeout(t *testing.T) {
	cfg, client := creds(t, false)
	cfg.HandshakeTimeout = 250 * time.Millisecond
	cfg.MaxPending = 1
	l, err := (quic.Transport{Server: cfg}).Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	c, err := quic.Dial(ctx, l.Addr().String(), client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var timeout net.Error
	if _, err := c.Read(make([]byte, 1)); err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Fatalf("stalled stream not evicted: %v", err)
	}
}
