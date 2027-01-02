package transport_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/plugins/transport/kcp"
	"github.com/nano-ecosystem/nano/plugins/transport/quic"
)

// BenchmarkEcho compares established, single-flight, 256-byte loopback
// exchanges. It excludes setup and has no Nano codec or application code.
func BenchmarkEcho(b *testing.B) {
	for _, name := range []string{"tcp", "tls", "kcp", "quic"} {
		b.Run(name, func(b *testing.B) {
			s, c := creds(b, false)
			listen := func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
			dial := func(ctx context.Context, addr string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			}
			switch name {
			case "tls":
				server, err := s.TLS()
				if err != nil {
					b.Fatal(err)
				}
				client, err := c.TLS()
				if err != nil {
					b.Fatal(err)
				}
				listen = func(addr string) (net.Listener, error) { return tls.Listen("tcp", addr, server) }
				dial = func(ctx context.Context, addr string) (net.Conn, error) {
					return (&tls.Dialer{Config: client}).DialContext(ctx, "tcp", addr)
				}
			case "kcp":
				listen = kcp.Transport{Server: s}.Listen
				dial = func(ctx context.Context, addr string) (net.Conn, error) { return kcp.Dial(ctx, addr, c) }
			case "quic":
				listen = quic.Transport{Server: s}.Listen
				dial = func(ctx context.Context, addr string) (net.Conn, error) { return quic.Dial(ctx, addr, c) }
			}
			l, err := listen("127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			done := make(chan error, 1)
			go func() {
				conn, e := l.Accept()
				if e != nil {
					done <- e
					return
				}
				defer func() { _ = conn.Close() }()
				buf := make([]byte, 256)
				for range b.N + 1 {
					if _, e = io.ReadFull(conn, buf); e != nil {
						break
					}
					if _, e = conn.Write(buf); e != nil {
						break
					}
				}
				done <- e
			}()
			client, err := dial(b.Context(), l.Addr().String())
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			_ = client.SetDeadline(time.Now().Add(2 * time.Minute))
			buf := make([]byte, 256)
			exchange := func() {
				if _, err := client.Write(buf); err != nil {
					b.Fatal(err)
				}
				if _, err := io.ReadFull(client, buf); err != nil {
					b.Fatal(err)
				}
			}
			exchange()
			latency := make([]time.Duration, b.N)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				start := time.Now()
				exchange()
				latency[i] = time.Since(start)
			}
			b.StopTimer()
			if err = <-done; err != nil {
				b.Fatal(err)
			}
			slices.Sort(latency)
			b.ReportMetric(float64(latency[b.N/2].Nanoseconds()), "p50-ns")
			b.ReportMetric(float64(latency[(b.N-1)*99/100].Nanoseconds()), "p99-ns")
		})
	}
}
