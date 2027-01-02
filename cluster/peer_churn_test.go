package cluster

import (
	"testing"
	"testing/synctest"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/session"
)

func roomPeer(addr string) *clusterpb.MemberInfo {
	return &clusterpb.MemberInfo{ServiceAddr: addr, Services: []string{"room"}}
}

func TestPublishedMemberSnapshot(t *testing.T) {
	h := NewHandler(&Node{}, nil)
	a, b := roomPeer("a"), roomPeer("b")
	h.initRemoteService([]*clusterpb.MemberInfo{a, b})
	old := h.findMembers("room")
	next := roomPeer("a")
	h.addRemoteService(next)
	replaced := h.findMembers("room")
	if len(replaced) != 2 || replaced[0] != next || replaced[1] != b {
		t.Fatal("re-registration changed member order")
	}
	h.delMember("a")
	if old[0] != a || old[1] != b || replaced[0] != next || replaced[1] != b {
		t.Fatal("membership update mutated a published snapshot")
	}
	if now := h.findMembers("room"); len(now) != 1 || now[0] != b {
		t.Fatal("incorrect survivor")
	}
}

func TestRemovalDuringSelection(t *testing.T) {
	for _, remove := range []string{"a", "b"} {
		t.Run(remove, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := session.New(nil)
				n := &Node{sessions: map[int64]*session.Session{s.ID(): s}}
				n.handler = NewHandler(n, nil)
				n.handler.initRemoteService([]*clusterpb.MemberInfo{roomPeer("a"), roomPeer("b")})
				entered, resume := make(chan struct{}), make(chan struct{})
				first := true
				n.RemoteServiceRoute = func(_ string, _ *session.Session, members []*clusterpb.MemberInfo) *clusterpb.MemberInfo {
					selected := members[0]
					if first {
						first = false
						close(entered)
						<-resume
					}
					return selected
				}
				result := make(chan error, 1)
				go func() {
					_, err := n.handler.selectRemoteAddr(s, "room.Join")
					result <- err
				}()
				<-entered
				// Removal must not wait for user code. Finish it before the selector returns.
				_, err := n.DelMember(t.Context(), &clusterpb.DelMemberRequest{ServiceAddr: remove})
				close(resume)
				if err != nil {
					t.Fatal(err)
				}
				err = <-result
				addr, cached := s.Router().Find("room")
				want := "b"
				if remove == "a" {
					if err == nil || cached {
						t.Fatalf("removed peer re-bound: %q, %v", addr, err)
					}
				} else {
					want = "a"
					if err != nil || !cached || addr != want {
						t.Fatalf("surviving peer lost: %q, %v", addr, err)
					}
				}
				if got, err := n.handler.selectRemoteAddr(s, "room.Join"); err != nil || got != want {
					t.Fatalf("next request: %q, %v", got, err)
				}
			})
		})
	}
}

func BenchmarkStickySelection(b *testing.B) {
	h := NewHandler(&Node{}, nil)
	h.remoteServices["room"] = []*clusterpb.MemberInfo{roomPeer("a"), roomPeer("b")}
	s := session.New(nil)
	s.Router().Bind("room", "a")
	b.ReportAllocs()
	for b.Loop() {
		if got, err := h.selectRemoteAddr(s, "room.Join"); got != "a" || err != nil {
			b.Fatal(got, err)
		}
	}
}
