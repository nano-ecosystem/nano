package cluster

import (
	"slices"
	"sync"
	"testing"

	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestHAMirrorReceipt(t *testing.T) {
	n := &Node{Options: Options{SeedHA: &SeedHA{}}}
	n.cluster = newCluster(n)
	n.cluster.addMember(&pb.MemberInfo{ServiceAddr: "room:1000"})
	n.cluster.addMember(&pb.MemberInfo{ServiceAddr: "chat:1001"})
	registry := mirrorRegistry{node: n}
	s := session.New(&agent{})
	n.sessions = map[int64]*session.Session{s.ID(): s}
	track := func(addr string, id int64) error {
		_, err := registry.Track(t.Context(), &pb.MirrorRequest{SessionId: id, ServiceAddr: addr})
		return err
	}
	if status.Code(track("room:1000", s.ID()+1)) != codes.NotFound || status.Code(track("other:9000", s.ID())) != codes.PermissionDenied {
		t.Fatal("accepted missing session or unregistered target")
	}
	for _, addr := range []string{"chat:1001", "room:1000", "room:1000"} {
		if err := track(addr, s.ID()); err != nil {
			t.Fatal(err)
		}
	}
	s.Router().Bind("chat", "chat:1001")
	n.removeMember("chat:1001")
	if got := n.closeTargets(s); !slices.Equal(got, []string{"room:1000"}) {
		t.Fatalf("targets after withdrawal: %v", got)
	}
	if status.Code(track("room:1000", s.ID())) != codes.NotFound || len(n.closeTargets(s)) != 0 {
		t.Fatal("reopened close snapshot")
	}
}

func TestHAMirrorDisconnectRace(t *testing.T) {
	n := &Node{Options: Options{SeedHA: &SeedHA{}}}
	n.cluster = newCluster(n)
	n.cluster.addMember(&pb.MemberInfo{ServiceAddr: "room:1000"})
	registry := mirrorRegistry{node: n}
	for range 64 {
		s := session.New(&agent{})
		n.sessions = map[int64]*session.Session{s.ID(): s}
		var err error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err = registry.Track(t.Context(), &pb.MirrorRequest{SessionId: s.ID(), ServiceAddr: "room:1000"})
		})
		got := n.closeTargets(s)
		wg.Wait()
		if (err == nil) != slices.Contains(got, "room:1000") {
			t.Fatal("acknowledged mirror escaped teardown")
		}
		n.deleteSession(s.ID())
	}
}

func TestHAMirrorUIDRelease(t *testing.T) {
	n := &Node{Options: Options{SeedHA: &SeedHA{}}}
	s := session.New(&acceptor{})
	if err := s.Bind(71); err != nil {
		t.Fatal(err)
	}
	n.storeSession(s)
	if len(n.SessionsByUID(71)) != 1 {
		t.Fatal("missing UID")
	}
	if _, err := n.SessionClosed(t.Context(), &pb.SessionClosedRequest{SessionId: s.ID()}); err != nil {
		t.Fatal(err)
	}
	if len(n.SessionsByUID(71)) != 0 {
		t.Fatal("closed mirror still indexed by UID")
	}
}

func TestHAMirrorCallbackToOrigin(t *testing.T) {
	n := &Node{ServiceAddr: "edge:9100", Options: Options{SeedHA: &SeedHA{}}}
	s := session.New(&agent{})
	n.sessions = map[int64]*session.Session{s.ID(): s}
	got, err := n.findOrCreateSession(s.ID(), n.ServiceAddr, 0, "")
	if err != nil || got != s {
		t.Fatalf("return call: %v", err)
	}
	n.closeTargets(s)
	if _, err := n.findOrCreateSession(s.ID(), n.ServiceAddr, 0, ""); status.Code(err) != codes.NotFound {
		t.Fatal("callback reopened closing session")
	}
	n.deleteSession(s.ID())
	if _, err := n.findOrCreateSession(s.ID(), n.ServiceAddr, 0, ""); status.Code(err) != codes.NotFound {
		t.Fatal("created a local mirror for absent owner")
	}
}
