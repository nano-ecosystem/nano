# Optional authenticated UDP streams for Nano

This Go module is independent of Core. Select **one** adapter per listener.
An existing TCP, TLS, WS, WSS or Hybrid application need not import either.
Both adapters implement the existing `cluster.Transport` interface and
return ordered byte streams. Neither implements the Nano handshake, player
authentication, session recovery or inter-node mTLS.

## Connect

Pin the module revision used by both endpoints. Import
`github.com/nano-ecosystem/nano/plugins/transport` and its `quic` or
`kcp` subpackage. On an Edge or Unified server:

```go
server := transport.Server{
    CertFile: "/run/secrets/edge-chain.pem",
    KeyFile:  "/run/secrets/edge-key.pem",
}
nano.Listen(":8443", nano.WithTransport(quic.Transport{Server: server}))
```

On the matching Go stream client:

```go
conn, err := quic.Dial(ctx, "edge.example.org:8443", transport.Client{
    ServerName: "edge.example.org", // DNS SAN, not a player identifier
})
if err != nil {
    return err
}
defer conn.Close()
// Write the Nano handshake first, then process the usual Nano packets.
```

Change **both** `quic` references to `kcp` for kcp-v1. Do not wrap either
adapter in another TLS listener. Use a real certificate for the endpoint,
load the key from a read-only private mount and rotate by rolling listeners.
For a private CA, pass a pool containing that CA as `Client.Roots`; nil
uses the system roots. A missing name, wrong CA, expired certificate or
unsupported ALPN is an error. Never retry in plaintext. The client verifies
the server; authenticate the player separately.

## Wire and lifecycle

- **kcp-v1**: UDP, a fresh random KCP conversation per client endpoint,
  ordered byte stream, MTU 1200, windows 128/128, no FEC, no KCP block
  cipher, NoDelay(1,20,2,0). TLS 1.3 with ALPN `nano/1` precedes Nano.
  Progress means a successful application read, not local writes. Keep
  reading heartbeats. KCP has no FIN; use TLS close notification and an
  idle timeout. An address change requires a new connection and login.
  **KCP does not authenticate source addresses or protect KCP headers.**
  Use only within a trusted or separately protected network with upstream
  validation and rate limits. TLS protects the stream, not UDP admission.
- **quic-v1**: QUIC v1 over UDP, mandatory TLS 1.3, ALPN `nano/1`,
  address validation (Retry), no 0-RTT, no datagrams. One client-initiated
  bidirectional stream (ID 0) per connection. The first write makes the
  stream visible to the server. No additional stream credit. QUIC stream
  and connection flow control apply. Reset, idle expiry or connection loss
  terminates the session. A validated path change on the same connection
  is not a new login. This is not HTTP/3 or WebTransport: use a separate
  WSS listener for ordinary browsers and WebGL.
- Server defaults: 32 concurrent adapter setup slots (1–1024), 5 s setup
  timeout, 60 s idle. QUIC has its own handshake and negotiated idle
  limits; adapter slots bound waiting for stream zero **after** QUIC
  acceptance, not all packets or library queues. The dial context bounds
  setup, with an additional 5 s cap. Set connection deadlines for later
  I/O. Do not retry a timed-out TLS write. Closing a listener interrupts
  admission; close active sessions before releasing the shared UDP socket.
  Close interrupts a blocked writer. Otherwise a final write can drain for
  up to one second after TLS close notification or stream FIN. This is
  best effort, not an acknowledgement or permission to replay a request.

## Deploy and test

Expose a distinct UDP port per profile. Example Kubernetes Service port:

```yaml
ports:
  - name: nano-quic
    port: 8443
    targetPort: 8443
    protocol: UDP
```

Use UDP-aware routing to the same Edge for the life of the connection.
A 5-tuple load balancer may break migration; use connection-ID-aware
routing for QUIC migration. Allow UDP in firewall and NetworkPolicy rules,
ensure the path supports at least 1200-byte UDP payloads, and keep health
checks on a separate endpoint. A TCP probe alone does not test UDP
reachability. Roll back by pointing clients at an already validated,
separate secure listener, never by protocol auto-detection.

Run in this directory:

```sh
go test -race -shuffle=on -count=10 -timeout=2m ./...
go test -c -o /tmp/stream.test
for profile in tcp tls kcp quic; do
  /usr/bin/time -l /tmp/stream.test -test.run='^$' \
    -test.bench="^BenchmarkEcho$/^$profile$" -test.benchtime=2000x -test.count=3
done
```

[Fault tests](impair_test.go) drop and reorder real loopback datagrams
and change the QUIC source port. [Stream tests](stream_test.go) cover
negative identities, deadlines, flow control and close. The benchmark
is separate: one established connection, one outstanding 256-byte echo,
no injected loss or Nano codec. Sample on macOS arm64, Apple M4 Pro,
Go 1.26.3, kcp-go v5.7.15 and quic-go v0.67.0. Latencies are the medians
of the three reported percentiles. CPU and peak RSS are **whole-process**
measurements per profile including setup, both endpoints and the harness.
These are not per-player costs or production targets.

| Profile | p50 µs | p99 µs | CPU user + sys, s | Peak RSS MiB |
| --- | ---: | ---: | ---: | ---: |
| TCP | 16.54 | 21.58 | 0.10 | 15.1 |
| TCP + TLS 1.3 | 16.54 | 21.21 | 0.08 | 16.3 |
| kcp-v1 | 37.00 | 67.38 | 0.31 | 17.5 |
| quic-v1 | 36.63 | 50.75 | 0.27 | 21.1 |
