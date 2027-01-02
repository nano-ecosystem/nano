// Package transport defines the versioned, authenticated Nano UDP profiles.
// Import the individual kcp or quic adapter only when it is needed.
package transport

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ALPN identifies Nano framing over the authenticated stream.
const ALPN = "nano/1"

// ErrProfile indicates invalid or unsupported settings. Never fall back to plaintext.
var ErrProfile = errors.New("transport: invalid profile")

// Server supplies a certificate chain and bounds for pending handshakes.
// Zero limits select 32 concurrent handshakes, 5s for initial setup and
// 60s of inactivity. These bounds do not replace a network admission policy.
type Server struct {
	CertFile, KeyFile             string
	MaxPending                    int
	HandshakeTimeout, IdleTimeout time.Duration
}

// Client verifies the peer against ServerName and Roots (nil uses system roots).
type Client struct {
	ServerName string
	Roots      *x509.CertPool
}

// TLS validates the server bounds before binding any socket.
func (s Server) TLS() (*tls.Config, error) {
	if s.CertFile == "" || s.KeyFile == "" || s.MaxPending < 0 || s.MaxPending > 1024 || s.HandshakeTimeout < 0 || s.IdleTimeout < 0 {
		return nil, ErrProfile
	}
	cert, err := tls.LoadX509KeyPair(s.CertFile, s.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("%w: load server certificate: %w", ErrProfile, err)
	}
	cfg := config()
	cfg.Certificates = []tls.Certificate{cert}
	return cfg, nil
}

// Limits resolves zero values to the same defaults for both adapters.
func (s Server) Limits() (pending int, handshake, idle time.Duration) {
	pending, handshake, idle = s.MaxPending, s.HandshakeTimeout, s.IdleTimeout
	if pending == 0 {
		pending = 32
	}
	if handshake == 0 {
		handshake = 5 * time.Second
	}
	if idle == 0 {
		idle = time.Minute
	}
	return
}

// TLS builds a fresh client config. This API has no verification bypass.
func (c Client) TLS() (*tls.Config, error) {
	if strings.TrimSpace(c.ServerName) == "" || strings.TrimSpace(c.ServerName) != c.ServerName {
		return nil, ErrProfile
	}
	cfg := config()
	cfg.RootCAs = c.Roots
	cfg.ServerName = c.ServerName
	return cfg, nil
}

func config() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		NextProtos: []string{ALPN},
		VerifyConnection: func(state tls.ConnectionState) error {
			if state.NegotiatedProtocol != ALPN {
				return fmt.Errorf("%w: require ALPN %s", ErrProfile, ALPN)
			}
			return nil
		},
	}
}
