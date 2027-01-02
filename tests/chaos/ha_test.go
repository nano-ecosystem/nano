//go:build chaos && (linux || darwin)

package chaos

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster"
	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/internal/devcert"
	"github.com/nano-ecosystem/nano/tests/e2e/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// faultStore is an atomic test double, not a consensus implementation.
// A private socket pair binds each writer to the child the test launched.
type faultStore struct {
	mu      sync.Mutex
	state   cluster.SeedRecord
	offline string
	events  []commit
	changed time.Time
}

func (s *faultStore) disconnect(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offline = id
}

func (s *faultStore) current() (cluster.SeedRecord, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.changed
}

type storeOp struct {
	Expected cluster.SeedVersion
	Next     *cluster.SeedRecord
}
type storeResult struct {
	Record           cluster.SeedRecord
	Applied, Offline bool
}

func (s *faultStore) execute(id string, q storeOp) storeResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offline == "*" || s.offline == id || q.Expected.Cluster != s.state.Cluster {
		return storeResult{Offline: true}
	}
	if q.Next == nil {
		return storeResult{Record: s.state}
	}
	if q.Expected != s.state.Version {
		return storeResult{}
	}
	r := *q.Next
	kind := mutation
	switch {
	case r.Epoch != s.state.Epoch:
		kind = elected
	case r.Owner == "":
		kind = revoked
	}
	if kind == elected {
		s.changed = time.Now()
	}
	s.events = append(s.events, commit{uint64(len(s.events)) + 1, r.Epoch, id, kind})
	s.state = r
	return storeResult{Applied: true}
}

func channel(t *testing.T) (net.Conn, *os.File) {
	t.Helper()
	sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range sockets {
		syscall.CloseOnExec(fd)
	}
	parent := os.NewFile(uintptr(sockets[0]), "parent")
	child := os.NewFile(uintptr(sockets[1]), "seed")
	t.Cleanup(func() { _ = child.Close() })
	conn, err := net.FileConn(parent)
	_ = parent.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, child
}

func (s *faultStore) attach(t *testing.T, id string, conn net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = conn.Close() }()
		in, out := json.NewDecoder(conn), json.NewEncoder(conn)
		for {
			var q storeOp
			if in.Decode(&q) != nil || out.Encode(s.execute(id, q)) != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = conn.Close(); <-done })
}

func resources(t *testing.T, conn net.Conn) [2]int {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var counts [2]int
	if err := json.NewDecoder(conn).Decode(&counts); err != nil || counts[0] < 1 || counts[1] < 1 {
		t.Fatalf("invalid resource probe: %v %v", counts, err)
	}
	return counts
}

func TestSeedHA(t *testing.T) {
	f, err := os.Create(filepath.Join(t.ArtifactDir(), "timeline.txt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	started := time.Now()
	record := func(format string, args ...any) {
		t.Helper()
		line := fmt.Sprintf(format, args...)
		t.Log(line)
		if _, err := fmt.Fprintf(f, "%v %s\n", time.Since(started), line); err != nil {
			t.Fatal(err)
		}
	}
	seed := uint64(278)
	if raw := os.Getenv("NANO_CHAOS_SEED"); raw != "" {
		seed, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	rng := rand.New(rand.NewPCG(seed, 13))
	bin := buildFixture(t, "../e2e/app")
	store := &faultStore{state: cluster.SeedRecord{Version: cluster.SeedVersion{Cluster: "chaos"}}}
	hosts := map[string]string{}
	seeds := map[string]*node{}
	addrs := map[string]string{}
	ids := []string{"seed-a", "seed-b", "seed-c"}
	rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	record("seed=%d control=%v edge=2 room=2 late-chat=1 mtls=true", seed, ids)
	for _, id := range ids {
		n := newNode(t, "seed", id, 0)
		seeds[id], addrs[id], hosts[id] = n, n.service, "127.0.0.1"
	}
	for _, id := range []string{"room-1", "room-2", "edge-1", "edge-2", "late-chat"} {
		hosts[id] = "127.0.0.1"
	}
	files, err := devcert.Prepare(t.TempDir(), hosts, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(addrs)
	if err != nil {
		t.Fatal(err)
	}
	streams := map[string]net.Conn{}
	start := func(n *node) *process {
		t.Helper()
		n.tls = files[n.label]
		n.endpoints = string(encoded)
		conn, file := channel(t)
		n.channel = file
		if n.role == "seed" {
			store.attach(t, n.label, conn)
		} else {
			streams[n.label] = conn
		}
		return n.start(t, bin, "")
	}
	live := map[string]*process{}
	for _, id := range ids {
		live[id] = start(seeds[id])
	}
	var peers []*process
	for i, role := range []string{"room", "room", "edge", "edge"} {
		n := newNode(t, role, fmt.Sprintf("%s-%d", role, i%2+1), i+1)
		peers = append(peers, start(n))
	}
	converge := func() {
		t.Helper()
		r, at := store.current()
		var view pb.MembershipView
		if r.Owner == "" || proto.Unmarshal(r.Snapshot, &view) != nil || view.Revision != r.Revision || len(view.Members) != len(peers) {
			t.Fatalf("bad committed view at %d", r.Revision)
		}
		var got, want []member
		boots := map[string]string{}
		for _, m := range view.Members {
			if m.GetInfo() == nil {
				t.Fatal("missing member identity")
			}
			got = append(got, member{m.NodeId, m.BootId, m.Info.ServiceAddr})
			boots[m.NodeId] = m.BootId
		}
		for _, p := range peers {
			want = append(want, member{p.label, boots[p.label], p.service})
		}
		if err := checkMembers(want, got); err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(&pb.MembershipView{Members: view.Members})
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(encoded))
		for _, p := range peers {
			var services []string
			for _, m := range view.Members {
				if m.NodeId != p.label {
					services = append(services, m.Info.Services...)
				}
			}
			slices.Sort(services)
			services = slices.Compact(services)
			p.wait(t, "fresh membership", func(s cluster.StatsSnapshot) bool {
				if !s.Ready || s.Seed == nil || s.Seed.Stale || s.Seed.Leader != r.Owner || s.Seed.Epoch != r.Epoch || s.Seed.Revision != r.Revision || s.ClusterMembers != len(peers)-1 {
					return false
				}
				if s.Seed.MembershipDigest != digest || !slices.Equal(s.RemoteServices, services) || !s.ClusterMTLS {
					t.Fatalf("%s disagrees at revision %d", p.label, r.Revision)
				}
				return true
			})
		}
		record("all %d peers agree: owner=%s epoch=%d revision=%d since election=%v", len(peers), r.Owner, r.Epoch, r.Revision, time.Since(at))
	}
	converge()
	a, b := join(t, peers[2], 1000), join(t, peers[3], 1001)
	if a.sid == b.sid || a.room == b.room {
		t.Fatal("expected distinct sessions on different shards")
	}
	probe := func(phase string) { a.probe(t, phase); b.probe(t, phase) }
	probe("initial")
	for i := range 12 {
		probe(fmt.Sprintf("warmup-%d", i))
	}
	baseline := map[string][2]int{}
	for _, p := range peers {
		baseline[p.label] = resources(t, streams[p.label])
	}
	expectRecovery := func(phase string, before cluster.SeedRecord, start time.Time) {
		t.Helper()
		for i := 0; ; i++ {
			probe(fmt.Sprintf("%s-%d", phase, i))
			r, at := store.current()
			if r.Epoch > before.Epoch {
				if r.Revision != before.Revision || at.Sub(start) > 12*time.Second {
					t.Fatalf("%s: election %.2fs or unexpected mutation", phase, at.Sub(start).Seconds())
				}
				converge()
				if time.Since(at) > 10*time.Second {
					t.Fatalf("%s: slow convergence", phase)
				}
				for _, p := range peers {
					record("phase=%s node=%s goroutines/sockets=%v", phase, p.label, resources(t, streams[p.label]))
				}
				record("%s election in %s; %d paired probes", phase, at.Sub(start), i+1)
				return
			}
			if time.Since(start) > 12*time.Second {
				t.Fatalf("no election: %s", phase)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	initial, _ := store.current()
	for _, id := range ids {
		if id != initial.Owner {
			live[id].kill(t)
			probe("standby-loss")
			live[id] = start(seeds[id])
			break
		}
	}
	if got, _ := store.current(); got.Epoch != initial.Epoch {
		t.Fatal("standby loss changed epoch")
	}
	startAt := time.Now()
	record("partition %s", initial.Owner)
	store.disconnect(initial.Owner)
	live[initial.Owner].wait(t, "demotion", func(s cluster.StatsSnapshot) bool { return !s.Ready && s.Seed != nil && s.Seed.Stale })
	if time.Since(startAt) > 8*time.Second {
		t.Fatal("slow demotion")
	}
	record("demoted after %v", time.Since(startAt))
	// The old Seed's RPC port is still reachable. An acknowledged leave
	// here would be unsafe even if the new leader later repaired the view.
	var staleView pb.MembershipView
	if err := proto.Unmarshal(initial.Snapshot, &staleView); err != nil {
		t.Fatal(err)
	}
	member := staleView.Members[0]
	old := controlClient(t, files[member.NodeId], addrs[initial.Owner])
	attempt, done := context.WithTimeout(t.Context(), time.Second)
	_, err = old.Reconcile(attempt, &pb.MembershipRequest{Cluster: initial.Cluster, Member: member, Epoch: initial.Epoch, Revision: initial.Revision, Leave: true})
	done()
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("isolated leader: %v", err)
	}
	expectRecovery("leader-partition", initial, startAt)
	store.disconnect("")
	probe("healed")
	startAt = time.Now()
	store.disconnect("*")
	before, _ := store.current()
	for _, p := range peers {
		p.wait(t, "unavailable", func(s cluster.StatsSnapshot) bool {
			return !s.Ready && s.Seed != nil && s.Seed.Stale && s.Seed.Leader == ""
		})
	}
	if time.Since(startAt) > 8*time.Second {
		t.Fatal("slow outage detection")
	}
	record("all peers unavailable after %v", time.Since(startAt))
	probe("no-quorum")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	if conn, err := client.DialTCP(ctx, peers[2].client); err == nil {
		_ = conn.Close()
		t.Fatal("admitted client while authority unavailable")
	}
	cancel()
	if got, _ := store.current(); got.Version != before.Version {
		t.Fatal("write without quorum")
	}
	startAt = time.Now()
	store.disconnect("")
	expectRecovery("quorum-restored", before, startAt)
	before, _ = store.current()
	startAt = time.Now()
	live[before.Owner].kill(t)
	expectRecovery("leader-kill", before, startAt)
	live[before.Owner] = start(seeds[before.Owner])
	before, _ = store.current()
	for _, id := range ids {
		live[id].kill(t)
	}
	probe("all-seeds-down")
	startAt = time.Now()
	for _, id := range ids {
		live[id] = start(seeds[id])
	}
	expectRecovery("control-restart", before, startAt)
	// Check growth only after warming every lazy RPC pool and restoring
	// all endpoints. Allow a bounded number of transient transport workers.
	for i := range 12 {
		probe(fmt.Sprintf("restored-%d", i))
	}
	for _, p := range peers {
		base := baseline[p.label]
		deadline := time.Now().Add(5 * time.Second)
		for {
			now := resources(t, streams[p.label])
			if now[0] <= base[0]+8 && now[1] <= base[1]+2 {
				record("node=%s goroutines/sockets baseline=%v restored=%v", p.label, base, now)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("growth on %s: %v -> %v", p.label, base, now)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for _, p := range []player{a, b} {
		if p.conn.UnmatchedResponses() != 0 {
			t.Fatal("unexpected response during fault")
		}
		if err := p.conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	drained := func(s cluster.StatsSnapshot) bool {
		return s.Connections == 0 && s.ActiveSessions == 0 && s.SchedulerQueueDepth == 0
	}
	for _, p := range peers {
		p.wait(t, "session cleanup", drained)
	}
	late := newNode(t, "chat", "late-chat", 5)
	peers = append(peers, start(late))
	converge()
	for _, p := range peers[2:4] {
		p.wait(t, "chat", func(s cluster.StatsSnapshot) bool { return slices.Contains(s.RemoteServices, "chat") })
	}
	// Reuse the same listener before its previous incarnation expires.
	// A replacement must wait, not silently inherit the previous ownership.
	oldChat, _ := store.current()
	peers[4].kill(t)
	startAt = time.Now()
	live[oldChat.Owner].kill(t)
	for {
		now, at := store.current()
		if now.Epoch > oldChat.Epoch && now.Revision == oldChat.Revision {
			record("election during replacement in %v", at.Sub(startAt))
			break
		}
		if time.Since(startAt) > 12*time.Second {
			t.Fatal("no failover before replacement")
		}
		time.Sleep(50 * time.Millisecond)
	}
	live[oldChat.Owner] = start(seeds[oldChat.Owner])
	peers[4] = start(late)
	replacement, _ := store.current()
	if replacement.Revision != oldChat.Revision+2 {
		t.Fatalf("missing eviction or replacement: %d -> %d", oldChat.Revision, replacement.Revision)
	}
	converge()
	assertOldLeaveRejected(t, files[late.label], oldChat, replacement, late.label, addrs[replacement.Owner])
	fresh := join(t, peers[2], 1002)
	fresh.probe(t, "late")
	ctx, cancel = context.WithTimeout(t.Context(), 4*time.Second)
	var result struct {
		SID, UID    int64
		Reply, Node string
	}
	err = fresh.conn.Request(ctx, "chat.CallRoom", map[string]string{"text": "new-incarnation"}, &result)
	cancel()
	if err != nil || result.SID != fresh.sid || result.UID != fresh.uid || result.Node == "" || result.Node == fresh.room || result.Reply != "computed:new-incarnation" {
		t.Fatalf("reply via replacement: %+v %v", result, err)
	}
	peers[4].stop(t)
	peers = peers[:4]
	converge()
	for _, p := range peers[2:] {
		p.wait(t, "removed route", func(s cluster.StatsSnapshot) bool { return !slices.Contains(s.RemoteServices, "chat") })
	}
	fresh.probe(t, "after-withdrawal")
	if fresh.conn.UnmatchedResponses() != 0 {
		t.Fatal("unexpected response after fault")
	}
	if err := fresh.conn.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		p.wait(t, "final drain", drained)
	}
	store.mu.Lock()
	events := slices.Clone(store.events)
	store.mu.Unlock()
	record("drained: connections=0 activeSessions=0 queue=0 unmatched=0 commits=%d", len(events))
	if err := checkAuthority(events); err != nil {
		t.Fatal(err)
	}
}

func assertOldLeaveRejected(t *testing.T, files devcert.Files, old, newer cluster.SeedRecord, id, addr string) {
	t.Helper()
	memberAt := func(record cluster.SeedRecord) *pb.Incarnation {
		var v pb.MembershipView
		if err := proto.Unmarshal(record.Snapshot, &v); err != nil {
			t.Fatal(err)
		}
		for _, m := range v.Members {
			if m.NodeId == id {
				return m
			}
		}
		t.Fatalf("missing %s at revision %d", id, record.Revision)
		return nil
	}
	stale, fresh := memberAt(old), memberAt(newer)
	if stale.BootId == fresh.BootId || stale.Info.ServiceAddr != fresh.Info.ServiceAddr {
		t.Fatal("invalid reincarnation control")
	}
	c := controlClient(t, files, addr)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := c.Reconcile(ctx, &pb.MembershipRequest{Cluster: old.Cluster, Member: stale, Epoch: old.Epoch, Revision: old.Revision, Leave: true})
	if status.Code(err) != codes.Aborted {
		t.Fatalf("old term: %v", err)
	}
	_, err = c.Reconcile(ctx, &pb.MembershipRequest{Cluster: old.Cluster, Member: stale, Epoch: newer.Epoch, Revision: old.Revision, Leave: true})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("delayed unregister: %v", err)
	}
	plain, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Close() }()
	if _, err = pb.NewSeedControlClient(plain).Reconcile(ctx, &pb.MembershipRequest{Cluster: old.Cluster}); status.Code(err) != codes.Unavailable {
		t.Fatalf("expected plaintext rejection: %v", err)
	}
}

func controlClient(t *testing.T, files devcert.Files, addr string) pb.SeedControlClient {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(files.Cert, files.Key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(files.CA)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(data) {
		t.Fatal("missing test CA")
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pb.NewSeedControlClient(conn)
}
