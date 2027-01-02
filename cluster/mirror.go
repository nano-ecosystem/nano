package cluster

import (
	"context"
	"maps"
	"slices"
	"sync"

	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// mirrorRegistry lives only on HA Edges. A sticky route tells us where to
// send future requests, not which processes have already created mirrors.
type mirrorRegistry struct {
	pb.UnimplementedMirrorRegistryServer
	node *Node
}

// Track serializes the receipt with session teardown. A concurrent receipt
// is either included in the close snapshot or explicitly rejected.
func (r *mirrorRegistry) Track(_ context.Context, req *pb.MirrorRequest) (*pb.MemberHandleResponse, error) {
	n := r.node
	addr := req.GetServiceAddr()
	n.cluster.mu.RLock()
	defer n.cluster.mu.RUnlock()
	if addr == "" || !slices.ContainsFunc(n.cluster.members, func(m *Member) bool { return m.memberInfo.ServiceAddr == addr }) {
		return nil, status.Error(codes.PermissionDenied, "cluster: unknown mirror host")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if s := n.sessions[req.GetSessionId()]; s != nil {
		if a, ok := s.NetworkEntity().(*agent); ok && !a.closingMirrors {
			if a.mirrors == nil {
				a.mirrors = make(map[string]struct{})
			}
			a.mirrors[addr] = struct{}{}
			return &pb.MemberHandleResponse{}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "cluster: session is no longer active")
}

func (n *Node) closeTargets(s *session.Session) []string {
	if n.SeedHA == nil {
		return s.Router().Addresses()
	}
	a, ok := s.NetworkEntity().(*agent)
	if !ok {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	a.closingMirrors = true
	targets := slices.Collect(maps.Keys(a.mirrors))
	a.mirrors = nil
	return targets
}

type mirrorReceipt struct {
	once sync.Once
	err  error
}

// The mirror is visible to SessionClosed before registration starts.
// Do the single round trip on the inbound RPC goroutine, never on a lane.
func (n *Node) registerMirror(s *session.Session, edge string) error {
	a, ok := s.NetworkEntity().(*acceptor)
	if !ok || a.edgeAddr != edge {
		return status.Error(codes.FailedPrecondition, "cluster: wrong session owner")
	}
	a.receipt.once.Do(func() {
		pool, err := n.rpcClient.getConnPool(edge)
		if err == nil {
			ctx, cancel := rpcContext()
			defer cancel()
			_, err = pb.NewMirrorRegistryClient(pool.Get()).Track(ctx, &pb.MirrorRequest{SessionId: s.ID(), ServiceAddr: n.ServiceAddr})
		}
		a.receipt.err = err
		if err != nil {
			n.mu.Lock()
			if n.sessions[s.ID()] == s {
				delete(n.sessions, s.ID())
			}
			n.mu.Unlock()
		}
	})
	if a.receipt.err != nil {
		return a.receipt.err
	}
	if n.findSession(s.ID()) != s {
		return status.Error(codes.NotFound, "cluster: closed during registration")
	}
	return nil
}

// A reverse call to the original Edge is not another remote mirror.
// Never recreate a missing local owner from a delayed request.
func (n *Node) ownedSession(sid int64) (*session.Session, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if s := n.sessions[sid]; s != nil {
		if a, ok := s.NetworkEntity().(*agent); ok && !a.closingMirrors {
			return s, nil
		}
	}
	return nil, status.Error(codes.NotFound, "cluster: missing session owner")
}
