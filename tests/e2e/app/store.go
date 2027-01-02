package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/nano-ecosystem/nano/cluster"
)

// fixtureStore uses the private descriptor inherited by a chaos Seed.
// The harness owns the other end; there is no address to dial or shared
// store to modify. This is not a deployment adapter.
type fixtureStore struct {
	conn net.Conn
	in   *json.Decoder
	out  *json.Encoder
}
type storeOp struct {
	Expected cluster.SeedVersion
	Next     *cluster.SeedRecord
}
type storeResult struct {
	Record           cluster.SeedRecord
	Applied, Offline bool
}

func chaosHA(cfg config, raw string) (cluster.SeedHA, error) {
	h := cluster.SeedHA{ClusterID: "chaos", NodeID: cfg.label}
	if err := json.Unmarshal([]byte(raw), &h.Seeds); err != nil {
		return h, err
	}
	file := os.NewFile(3, "chaos")
	if file == nil {
		return h, errors.New("missing chaos descriptor")
	}
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		return h, err
	}
	if cfg.role == "seed" {
		h.Store = &fixtureStore{conn, json.NewDecoder(conn), json.NewEncoder(conn)}
	} else {
		go reportResources(conn)
	}
	return h, nil
}

// Requests are serialized by the candidate. Never reuse a stream after a
// transport failure: a late response could be mistaken for another commit.
func (s *fixtureStore) call(ctx context.Context, op storeOp) (storeResult, error) {
	var result storeResult
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Second)
	}
	if s.conn.SetDeadline(deadline) != nil || s.out.Encode(op) != nil || s.in.Decode(&result) != nil {
		_ = s.conn.Close()
		return storeResult{}, errors.New("test store stream interrupted")
	}
	if result.Offline {
		return storeResult{}, errors.New("test store unavailable")
	}
	return result, nil
}

func (s *fixtureStore) Read(ctx context.Context, id string) (cluster.SeedRecord, error) {
	r, err := s.call(ctx, storeOp{Expected: cluster.SeedVersion{Cluster: id}})
	return r.Record, err
}

func (s *fixtureStore) CompareAndSwap(ctx context.Context, prev cluster.SeedVersion, next cluster.SeedRecord) (bool, error) {
	r, err := s.call(ctx, storeOp{prev, &next})
	return r.Applied, err
}

// reportResources samples only this process on the private test stream.
func reportResources(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	out := json.NewEncoder(conn)
	var request [1]byte
	for {
		if _, err := conn.Read(request[:]); err != nil {
			return
		}
		dir, err := os.Open("/dev/fd")
		if err != nil {
			return
		}
		fds, err := dir.Readdirnames(-1)
		_ = dir.Close()
		if err != nil {
			return
		}
		sockets := 0
		for _, fd := range fds {
			if st, err := os.Stat("/dev/fd/" + fd); err == nil && st.Mode()&os.ModeSocket != 0 {
				sockets++
			}
		}
		if out.Encode([2]int{runtime.NumGoroutine(), sockets}) != nil {
			return
		}
	}
}
