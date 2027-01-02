package seed

import (
	"testing"

	"github.com/nano-ecosystem/nano/examples/cluster/protocol"
	"github.com/nano-ecosystem/nano/nanotest"
	"github.com/nano-ecosystem/nano/session"
)

func TestRegistrationBalanceAndDisconnect(t *testing.T) {
	old := topicService
	topicService = newTopicService()
	t.Cleanup(func() { topicService = old })
	a, first := nanotest.NewSession()
	b, second := nanotest.NewSession()
	for i, s := range []*session.Session{a, b} {
		req := &protocol.NewUserRequest{Nickname: []string{"alice", "bob"}[i], GateUid: int64(17 + i)}
		if err := topicService.NewUser(t.Context(), s, req); err != nil {
			t.Fatal(err)
		}
		u := topicService.users[s.UID()]
		if u == nil || u.seedID != s.UID() || u.edgeID != req.GateUid || u.nickname != req.Nickname || u.session != s {
			t.Fatalf("wrong user %+v", u)
		}
	}
	if a.UID() == b.UID() || first.FindResponseByRoute("onMembers").(*ExistsMembersResponse).Members != "" ||
		second.FindResponseByRoute("onMembers").(*ExistsMembersResponse).Members != "alice" {
		t.Fatal("incorrect UID or membership snapshot")
	}
	stats := &protocol.MasterStats{Uid: a.UID()}
	if err := topicService.Stats(t.Context(), a, stats); err != nil {
		t.Fatal(err)
	}
	if first.FindResponseByRoute("onBalance").(*UserBalanceResponse).CurrentBalance != 999 ||
		topicService.users[a.UID()].message != 1 || topicService.users[b.UID()].balance != 1000 {
		t.Fatal("balance credited to wrong player")
	}
	OnSessionClosed(a)
	if err := topicService.Stats(t.Context(), a, stats); err == nil || len(topicService.users) != 1 {
		t.Fatal("stale user accepted")
	}
	OnSessionClosed(b)
	if len(topicService.users) != 0 {
		t.Fatal("stale membership")
	}
}
