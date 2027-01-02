package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/component"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSeedHAConfig(t *testing.T) {
	ca := issue(t, nil, nil)
	cert := issue(t, ca, nil)
	for i, edit := range []func(*Node){
		func(n *Node) { n.mtls = nil },
		func(n *Node) { n.SeedHA.ClusterID = " " },
		func(n *Node) { n.SeedHA.NodeID = "other" },
		func(n *Node) { n.SeedHA.Store = nil },
		func(n *Node) { n.SeedHA.Seeds["b"] = n.ServiceAddr },
		func(n *Node) { delete(n.SeedHA.Seeds, "b") },
		func(n *Node) { n.SeedHA.Seeds["b"] = ":1234" },
		func(n *Node) { n.SeedAddr = "localhost:3210" },
		func(n *Node) { n.ClientAddr = freeLocalAddr(t) },
		func(n *Node) { n.IsSeed = false },
		func(n *Node) { n.Discovery = newMemoryDiscoveryHub().newClient() },
		func(n *Node) { n.IsSeed = false; n.SeedHA.Store = nil },
		func(n *Node) { n.Components.Register(&BenchComp{}) },
		func(n *Node) { n.SetSeedHA(*n.SeedHA) },
	} {
		n := cert.node(t)
		n.SetSeedHA(SeedHA{ClusterID: "arena", NodeID: "a", Seeds: map[string]string{"a": n.ServiceAddr, "b": freeLocalAddr(t)}, Store: &controlDB{}})
		edit(n)
		if err := n.Startup(); err == nil || n.cluster != nil {
			t.Fatalf("case %d reached startup: %v", i, err)
		}
	}
}

func TestSeedHARuntime(t *testing.T) {
	ca := issue(t, nil, nil)
	db := &controlDB{}
	a, b := issue(t, ca, nil).node(t), issue(t, ca, nil).node(t)
	endpoints := map[string]string{"a": a.ServiceAddr, "b": b.ServiceAddr}
	start := func(n *Node, id string, store SeedStore) func() {
		n.SetSeedHA(SeedHA{ClusterID: "arena", NodeID: id, Seeds: endpoints, Store: store})
		if err := n.Startup(); err != nil {
			t.Fatal(err)
		}
		live := true
		stop := func() {
			if live {
				n.Shutdown()
				live = false
			}
		}
		t.Cleanup(stop)
		return stop
	}
	wait := func(n *Node, f func(StatsSnapshot) bool) {
		t.Helper()
		timeout := time.NewTimer(12 * time.Second)
		defer timeout.Stop()
		for !f(n.Stats()) {
			select {
			case <-timeout.C:
				t.Fatalf("not converged: %+v %+v", n.Stats(), n.Stats().Seed)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	stop := start(a, "a", db)
	wait(a, func(s StatsSnapshot) bool { return s.Ready && s.Seed.Leader == "a" })
	start(b, "b", db)
	room := issue(t, ca, nil).node(t)
	room.IsSeed = false
	room.Components.Register(&BenchComp{}, component.WithName("Room"))
	stopRoom := start(room, "room", nil)
	edge := issue(t, ca, nil).node(t)
	edge.IsSeed = false
	edge.ClientAddr = freeLocalAddr(t)
	start(edge, "edge", nil)
	if edge.Role() != RoleEdge || room.Role() != RoleDomain || edge.SeedHA.Store != nil {
		t.Fatal("incorrect HA roles")
	}
	ready := func(s StatsSnapshot) bool {
		return s.Ready && s.Seed.Leader == "a" && s.Seed.Epoch == 1 && s.ClusterMembers == 1 && slices.Contains(s.RemoteServices, "Room")
	}
	wait(edge, ready)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	pool, err := edge.rpcClient.getConnPool(a.ServiceAddr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pb.NewSeedClient(pool.Get()).Register(ctx, &pb.RegisterRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("legacy registration: %v", err)
	}
	if _, err := edge.DelMember(ctx, &pb.DelMemberRequest{ServiceAddr: room.ServiceAddr}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unversioned leave: %v", err)
	}
	if _, err := edge.NewMember(ctx, &pb.NewMemberRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unversioned join: %v", err)
	}
	fake := controlMember()
	fake.Info.ServiceAddr = "unrelated.invalid:9999"
	if _, err := pb.NewSeedControlClient(pool.Get()).Reconcile(ctx, &pb.MembershipRequest{Cluster: "arena", Member: fake}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("spoofed member: %v", err)
	}
	edgePool, err := room.rpcClient.getConnPool(edge.ServiceAddr)
	if err != nil {
		t.Fatal(err)
	}
	registry := pb.NewMirrorRegistryClient(edgePool.Get())
	for addr, want := range map[string]codes.Code{room.ServiceAddr: codes.NotFound, fake.Info.ServiceAddr: codes.PermissionDenied, edge.ServiceAddr: codes.PermissionDenied} {
		if _, err := registry.Track(ctx, &pb.MirrorRequest{ServiceAddr: addr, SessionId: 31}); status.Code(err) != want {
			t.Fatalf("invalid receipt: %s: %v", addr, err)
		}
	}
	stop()
	wait(edge, func(s StatsSnapshot) bool {
		return s.Ready && s.Seed.Leader == "b" && s.Seed.Epoch == 2 && s.ClusterMembers == 1 && slices.Contains(s.RemoteServices, "Room")
	})
	db.outage(true)
	wait(edge, func(s StatsSnapshot) bool { return !s.Ready && s.Seed.Stale && s.Seed.Leader == "" })
	rec := httptest.NewRecorder()
	edge.HealthHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != 503 || !slices.Contains(edge.Stats().RemoteServices, "Room") {
		t.Fatal("loss of authority removed healthy routes or allowed admission")
	}
	db.outage(false)
	wait(edge, func(s StatsSnapshot) bool { return s.Ready && s.Seed.Epoch == 3 })
	stopRoom()
	wait(edge, func(s StatsSnapshot) bool { return s.Ready && s.ClusterMembers == 0 && len(s.RemoteServices) == 0 })
}

func TestHAReplicaRejectsStaleViews(t *testing.T) {
	self := controlMember()
	n := &Node{ServiceAddr: self.Info.ServiceAddr, Options: Options{SeedHA: &SeedHA{}}}
	r := &seedReplica{node: n, self: self, last: &pb.MembershipView{Epoch: 3, Revision: 8, SeedId: "c", Members: []*pb.Incarnation{self}}}
	for _, v := range []*pb.MembershipView{{Epoch: 2, Revision: 9}, {Epoch: 4, Revision: 6}, {Epoch: 3, Revision: 8, SeedId: "other"}} {
		if r.accepts(v) {
			t.Fatal("accepted rolled back authority")
		}
	}
	for _, members := range [][]*pb.Incarnation{nil, {self, self}, {self, {NodeId: "unknown"}}} {
		if r.install(&pb.MembershipView{Revision: 8, Members: members}) {
			t.Fatal("accepted invalid peers")
		}
	}
	n.replica = r
	if n.accepting() {
		t.Fatal("admission without authority")
	}
	r.observed.Store(&seedObservation{at: time.Now().Add(-time.Hour), status: SeedStatus{Leader: "a"}})
	if n.accepting() || !n.seedStatus().Stale || n.seedStatus().Leader != "" {
		t.Fatal("old status treated as fresh")
	}
}
