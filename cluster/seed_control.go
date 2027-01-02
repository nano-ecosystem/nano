package cluster

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/internal/seed"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// SeedHA configures a single HA trust domain. Seeds maps stable Seed IDs
// to advertised gRPC addresses. Only a dedicated Seed receives a Store.
type SeedHA struct {
	ClusterID string
	NodeID    string
	Seeds     map[string]string
	Store     SeedStore
}

const (
	seedLease   = 6 * time.Second
	seedRenew   = 2 * time.Second
	controlTick = time.Second
	memberGrace = 8 * time.Second
	storeBudget = 750 * time.Millisecond
)

var (
	noAuthority   = status.Error(codes.Unavailable, "seed: authority unavailable")
	staleView     = status.Error(codes.Aborted, "seed: refresh membership view")
	invalidMember = status.Error(codes.InvalidArgument, "seed: invalid membership request")
)

type controlRequest struct {
	ctx   context.Context
	req   *pb.MembershipRequest
	reply chan controlReply
}
type controlReply struct {
	view *pb.MembershipView
	err  error
}

// The control goroutine owns the candidate and heartbeat state. It never
// calls a remote member, the application scheduler or application code.
type seedControl struct {
	pb.UnimplementedSeedControlServer
	cfg       SeedHA
	candidate *seed.Candidate
	ctx       context.Context
	cancel    context.CancelFunc
	inbox     chan controlRequest
	done      chan struct{}

	renewAt time.Time
	valid   atomic.Bool
	seen    map[string]time.Time
}

func newSeedControl(cfg SeedHA) *seedControl {
	c, err := seed.New(cfg.Store, cfg.ClusterID, cfg.NodeID, seedLease)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &seedControl{cfg: cfg, candidate: c, ctx: ctx, cancel: cancel, inbox: make(chan controlRequest), done: make(chan struct{})}
}

func (h *seedControl) start() { go h.run() }
func (h *seedControl) stop()  { h.cancel(); <-h.done }

func (h *seedControl) run() {
	defer close(h.done)
	ticker := time.NewTicker(controlTick)
	defer ticker.Stop()
	h.tick()
	for {
		select {
		case <-h.ctx.Done():
			ctx, cancel := context.WithTimeout(context.Background(), storeBudget)
			_ = h.candidate.Release(ctx)
			cancel()
			return
		case <-ticker.C:
			h.tick()
		case op := <-h.inbox:
			if op.ctx.Err() != nil {
				continue
			}
			// Once accepted, bound the write by our own budget. An RPC cancellation
			// must not cause a partially acknowledged update to be replayed.
			ctx, cancel := context.WithTimeout(h.ctx, storeBudget)
			view, err := h.reconcile(ctx, op.req)
			cancel()
			op.reply <- controlReply{view, err}
		}
	}
}

func (h *seedControl) tick() {
	ctx, cancel := context.WithTimeout(h.ctx, storeBudget)
	defer cancel()
	now := time.Now()
	if _, ok := h.candidate.Current(); !ok {
		h.valid.Store(false)
		h.seen = nil
		if err := h.candidate.Campaign(ctx); err != nil {
			return
		}
		h.renewAt = now.Add(seedRenew)
	} else if !now.Before(h.renewAt) {
		if err := h.candidate.Renew(ctx); err != nil {
			return
		}
		h.renewAt = now.Add(seedRenew)
	}
	r, ok := h.candidate.Current()
	if !ok {
		return
	}
	v, err := h.decode(r)
	if err != nil {
		return
	}
	h.valid.Store(true)
	if h.seen == nil {
		// Previous heartbeat timestamps are not portable across machines.
		h.seen = make(map[string]time.Time, len(v.Members))
		for _, m := range v.Members {
			h.seen[m.NodeId] = now
		}
		return
	}
	var expired []string
	v.Members = slices.DeleteFunc(v.Members, func(m *pb.Incarnation) bool {
		if now.Sub(h.seen[m.NodeId]) < memberGrace {
			return false
		}
		expired = append(expired, m.NodeId)
		return true
	})
	if len(expired) > 0 && h.persist(ctx, r.Version, v) == nil {
		for _, id := range expired {
			delete(h.seen, id)
		}
	}
}

func validIdentity(s string) bool { return s != "" && len(s) <= 255 && strings.TrimSpace(s) == s }

func (cfg *SeedHA) validMember(m *pb.Incarnation) bool {
	if !validIdentity(m.GetNodeId()) || !validIdentity(m.GetBootId()) || m.Info == nil {
		return false
	}
	if _, err := peerHost(m.Info.ServiceAddr); err != nil {
		return false
	}
	for id, addr := range cfg.Seeds {
		if addr == m.Info.ServiceAddr || id == m.NodeId {
			return false
		}
	}
	return true
}

// Reconcile observes the current role or submits a versioned membership
// change. Only confirmed leaders may return an authoritative snapshot.
func (h *seedControl) Reconcile(ctx context.Context, q *pb.MembershipRequest) (*pb.MembershipView, error) {
	if q.GetCluster() != h.cfg.ClusterID || (q.Member == nil && q.Leave) || (q.Member != nil && !h.cfg.validMember(q.Member)) {
		return nil, invalidMember
	}
	op := controlRequest{ctx, q, make(chan controlReply, 1)}
	select {
	case <-h.ctx.Done():
		return nil, noAuthority
	case <-ctx.Done():
		return nil, ctx.Err()
	case h.inbox <- op:
	}
	select {
	case <-h.ctx.Done():
		return nil, noAuthority
	case <-ctx.Done():
		return nil, ctx.Err()
	case reply := <-op.reply:
		return reply.view, reply.err
	}
}

func (h *seedControl) decode(r SeedRecord) (*pb.MembershipView, error) {
	v := &pb.MembershipView{}
	if len(r.Snapshot) != 0 {
		if proto.Unmarshal(r.Snapshot, v) != nil || v.Cluster != r.Cluster || v.Revision != r.Revision || v.Epoch > r.Epoch || v.Epoch == 0 {
			return nil, noAuthority
		}
	} else if r.Revision != 0 {
		return nil, noAuthority
	}
	ids, addrs := map[string]bool{}, map[string]bool{}
	for _, m := range v.Members {
		if !h.cfg.validMember(m) || ids[m.NodeId] || addrs[m.Info.ServiceAddr] {
			return nil, noAuthority
		}
		ids[m.NodeId], addrs[m.Info.ServiceAddr] = true, true
	}
	v.Cluster, v.SeedId, v.Epoch, v.Active = r.Cluster, r.Owner, r.Epoch, true
	return v, nil
}

func (h *seedControl) persist(ctx context.Context, base SeedVersion, v *pb.MembershipView) error {
	v.Revision = base.Revision + 1
	if proto.Size(v) > 512<<10 {
		return status.Error(codes.ResourceExhausted, "seed: membership capacity exceeded")
	}
	data, err := proto.Marshal(v)
	if err != nil || h.candidate.Apply(ctx, base, data) != nil {
		return noAuthority
	}
	return nil
}

func (h *seedControl) reconcile(ctx context.Context, q *pb.MembershipRequest) (*pb.MembershipView, error) {
	r, active := h.candidate.Current()
	if !active {
		if q.Member != nil {
			return nil, noAuthority
		}
		return &pb.MembershipView{Cluster: h.cfg.ClusterID, SeedId: h.cfg.NodeID}, nil
	}
	// Never use the local grant alone, even for an unchanged heartbeat.
	if h.candidate.Confirm(ctx) != nil {
		return nil, noAuthority
	}
	v, err := h.decode(r)
	if err != nil || h.seen == nil {
		return nil, noAuthority
	}
	m := q.Member
	if m == nil {
		return v, nil
	}
	if q.Epoch != v.Epoch || q.Revision > v.Revision {
		return nil, staleView
	}
	for i, other := range v.Members {
		if other.NodeId != m.NodeId && other.Info.ServiceAddr != m.Info.ServiceAddr {
			continue
		}
		if !proto.Equal(m, other) {
			return nil, status.Error(codes.AlreadyExists, "seed: member ID or address already in use")
		}
		if q.Leave {
			v.Members = slices.Delete(v.Members, i, i+1)
			if err := h.persist(ctx, r.Version, v); err != nil {
				return nil, err
			}
			delete(h.seen, m.NodeId)
		} else {
			h.seen[m.NodeId] = time.Now()
		}
		return v, nil
	}
	if q.Leave {
		return v, nil
	}
	if q.Revision != v.Revision {
		return nil, staleView
	}
	v.Members = append(v.Members, proto.Clone(m).(*pb.Incarnation))
	if err := h.persist(ctx, r.Version, v); err != nil {
		return nil, err
	}
	h.seen[m.NodeId] = time.Now()
	return v, nil
}
