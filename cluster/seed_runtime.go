package cluster

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// SetSeedHA configures storage-backed membership instead of the legacy Seed
// RPC. Only a Seed receives a store. Mixed modes fail before binding.
func (o *Options) SetSeedHA(cfg SeedHA) {
	cfg.Seeds = maps.Clone(cfg.Seeds)
	o.duplicateHA = o.SeedHA != nil
	o.SeedHA = &cfg
}

func (n *Node) validateHA() error {
	cfg := n.SeedHA
	if cfg == nil {
		return nil
	}
	if n.OnMemberRemoved != nil {
		return errors.New("cluster: WithOnMemberRemoved requires the legacy Seed; HA uses membership snapshots")
	}
	if n.duplicateHA || n.SeedAddr != "" || n.Discovery != nil || n.mtls == nil {
		return errors.New("cluster: configure Seed HA once with cluster mTLS, without SeedAddr or Discovery")
	}
	if !validIdentity(cfg.ClusterID) || !validIdentity(cfg.NodeID) || len(cfg.Seeds) < 2 || len(cfg.Seeds) > 32 {
		return errors.New("cluster: Seed HA requires cluster ID, stable node ID and 2-32 distinct Seed endpoints")
	}
	addrs := make(map[string]bool)
	for id, addr := range cfg.Seeds {
		if _, err := peerHost(addr); err != nil || !validIdentity(id) || addrs[addr] {
			return errors.New("cluster: invalid or duplicate HA Seed endpoint")
		}
		addrs[addr] = true
	}
	if n.IsSeed {
		if cfg.Store == nil || cfg.Seeds[cfg.NodeID] != n.ServiceAddr || n.ClientAddr != "" || len(n.Components.List()) != 0 {
			return errors.New("cluster: dedicated HA Seed requires its own endpoint and shared store, without client listener or components")
		}
	} else if cfg.Store != nil || cfg.Seeds[cfg.NodeID] != "" || addrs[n.ServiceAddr] {
		return errors.New("cluster: HA member must have a distinct identity and no store")
	}
	return nil
}

// SeedStatus is a local observation, not permission to mutate membership.
// Peers maps configured Seed IDs to leader, standby or unavailable.
type SeedStatus struct {
	// MembershipDigest compares complete member snapshots without publishing
	// their addresses or process IDs. It is diagnostic, not an authorization.
	MembershipDigest string            `json:"membershipDigest,omitempty"`
	Leader           string            `json:"leader,omitempty"`
	Epoch            uint64            `json:"epoch"`
	Revision         uint64            `json:"revision"`
	Stale            bool              `json:"stale"`
	Peers            map[string]string `json:"peers"`
}

type seedObservation struct {
	status SeedStatus
	at     time.Time
}

type seedReplica struct {
	node     *Node
	self     *pb.Incarnation
	clients  map[string]pb.SeedControlClient
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	observed atomic.Pointer[seedObservation]
	last     *pb.MembershipView
}

func (n *Node) startReplica(info *pb.MemberInfo) error {
	clients := make(map[string]pb.SeedControlClient)
	for id, addr := range n.SeedHA.Seeds {
		pool, err := n.rpcClient.getConnPool(addr)
		if err != nil {
			return err
		}
		// Use one long-lived HTTP/2 connection per authority, not a rotating
		// connection on every heartbeat.
		clients[id] = pb.NewSeedControlClient(pool.Get())
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &seedReplica{node: n, clients: clients, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		self: &pb.Incarnation{NodeId: n.SeedHA.NodeID, BootId: uuid.NewString(), Info: info}}
	startup, stop := context.WithTimeout(ctx, 2*seedLease)
	defer stop()
	for {
		if r.sync(startup) {
			n.replica = r
			go r.run()
			return nil
		}
		select {
		case <-startup.Done():
			cancel()
			return errors.New("cluster: no confirmed Seed HA registration before startup deadline")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (r *seedReplica) run() {
	defer close(r.done)
	ticker := time.NewTicker(controlTick)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			r.sync(r.ctx)
		}
	}
}

func (r *seedReplica) stop() {
	r.cancel()
	<-r.done
	if r.last == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlTick)
	defer cancel()
	_, _ = r.clients[r.last.SeedId].Reconcile(ctx, &pb.MembershipRequest{Cluster: r.last.Cluster, Member: r.self, Epoch: r.last.Epoch, Revision: r.last.Revision, Leave: true})
}

// Discover all configured roles concurrently. Never follow a returned dial
// address. Two apparent leaders in one observation mean retry, not tie-break.
func (r *seedReplica) probe(ctx context.Context, peers map[string]string) *pb.MembershipView {
	ctx, cancel := context.WithTimeout(ctx, storeBudget)
	defer cancel()
	var wg sync.WaitGroup
	views := make(chan *pb.MembershipView, len(r.clients))
	ns := r.node.SeedHA.ClusterID
	for id, client := range r.clients {
		peers[id] = "unavailable"
		wg.Go(func() {
			v, err := client.Reconcile(ctx, &pb.MembershipRequest{Cluster: ns})
			if err == nil && v.GetCluster() == ns && v.SeedId == id {
				views <- v
			}
		})
	}
	wg.Wait()
	close(views)
	leaders := 0
	var leader *pb.MembershipView
	for v := range views {
		peers[v.SeedId] = "standby"
		if v.Active {
			leaders++
			leader = v
			peers[v.SeedId] = "leader"
		}
	}
	if leaders != 1 {
		return nil
	}
	return leader
}

func (r *seedReplica) sync(parent context.Context) bool {
	next := &seedObservation{status: SeedStatus{Stale: true, Peers: make(map[string]string)}, at: time.Now()}
	if r.last != nil {
		next.status.Epoch, next.status.Revision = r.last.Epoch, r.last.Revision
	}
	defer r.observed.Store(next)
	v := r.probe(parent, next.status.Peers)
	if v == nil || !r.accepts(v) {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, controlTick)
	defer cancel()
	got, err := r.clients[v.SeedId].Reconcile(ctx, &pb.MembershipRequest{
		Cluster: v.Cluster, Member: r.self, Epoch: v.Epoch, Revision: v.Revision})
	if err != nil || ctx.Err() != nil || !got.GetActive() || got.Cluster != v.Cluster || got.SeedId != v.SeedId ||
		got.Epoch != v.Epoch || got.Revision < v.Revision || !r.install(got) {
		return false
	}
	next.status.Leader, next.status.Epoch, next.status.Revision = got.SeedId, got.Epoch, got.Revision
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(&pb.MembershipView{Members: got.Members})
	if err != nil {
		return false
	}
	digest := sha256.Sum256(data)
	next.status.MembershipDigest = hex.EncodeToString(digest[:])
	next.status.Stale = false
	r.last = got
	return true
}

func (r *seedReplica) accepts(v *pb.MembershipView) bool {
	old := r.last
	return v.Epoch > 0 && (old == nil || (v.Epoch >= old.Epoch && v.Revision >= old.Revision &&
		(v.Epoch > old.Epoch || v.SeedId == old.SeedId)))
}

func (r *seedReplica) install(v *pb.MembershipView) bool {
	n := r.node
	members := map[string]*pb.Incarnation{}
	ids := map[string]bool{}
	for _, m := range v.Members {
		if !n.SeedHA.validMember(m) || members[m.Info.ServiceAddr] != nil || ids[m.NodeId] {
			return false
		}
		members[m.Info.ServiceAddr] = m
		ids[m.NodeId] = true
	}
	if !proto.Equal(members[n.ServiceAddr], r.self) {
		return false
	}
	if r.last != nil {
		if r.last.Revision == v.Revision {
			if len(r.last.Members) != len(members) {
				return false
			}
			for _, m := range r.last.Members {
				if !proto.Equal(members[m.Info.ServiceAddr], m) {
					return false
				}
			}
			return true
		}
		for _, old := range r.last.Members {
			addr := old.Info.ServiceAddr
			if addr == n.ServiceAddr {
				continue
			}
			if proto.Equal(old, members[addr]) {
				delete(members, addr)
				continue
			}
			n.removeMember(addr)
			n.rpcClient.retire(addr)
		}
	}
	for _, m := range v.Members {
		if addr := m.Info.ServiceAddr; addr != n.ServiceAddr && members[addr] != nil {
			n.handler.addRemoteService(m.Info)
			n.cluster.addMember(m.Info)
		}
	}
	return true
}

func (c *rpcClient) retire(addr string) {
	c.Lock()
	p := c.pools[addr]
	delete(c.pools, addr)
	c.Unlock()
	if p != nil {
		p.Close()
	}
}

func (n *Node) seedStatus() *SeedStatus {
	if n.control != nil {
		id := n.SeedHA.NodeID
		if r, ok := n.control.candidate.Current(); ok && n.control.valid.Load() {
			return &SeedStatus{Leader: id, Epoch: r.Epoch, Revision: r.Revision, Peers: map[string]string{id: "leader"}}
		}
		return &SeedStatus{Stale: true, Peers: map[string]string{id: "standby"}}
	}
	if n.replica == nil {
		return nil
	}
	snap := n.replica.observed.Load()
	if snap == nil {
		return &SeedStatus{Stale: true}
	}
	s := snap.status
	s.Peers = maps.Clone(s.Peers)
	if time.Since(snap.at) >= 3*controlTick {
		s.Stale = true
		s.Leader = ""
		clear(s.Peers)
	}
	return &s
}

func (n *Node) accepting() bool {
	if n.replica == nil {
		return true
	}
	o := n.replica.observed.Load()
	return o != nil && !o.status.Stale && time.Since(o.at) < 3*controlTick
}

var legacyUpdate = status.Error(codes.FailedPrecondition, "cluster: legacy membership update disabled in Seed HA mode")
