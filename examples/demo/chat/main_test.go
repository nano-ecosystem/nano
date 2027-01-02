package main

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nano-ecosystem/nano/codec"
	"github.com/nano-ecosystem/nano/internal/env"

	"github.com/nano-ecosystem/nano/nanotest"
	"github.com/nano-ecosystem/nano/pipeline"
	"github.com/nano-ecosystem/nano/session"
)

func fresh[T any](_ *T) *T { return new(T) }

func TestRoomMembershipAndTraffic(t *testing.T) {
	old := env.Codec
	env.Codec = codec.JSON()
	t.Cleanup(func() { env.Codec = old })
	previous := session.Lifetime
	session.Lifetime = fresh(previous)
	t.Cleanup(func() { session.Lifetime = previous })
	ctx := t.Context()
	m := NewRoomManager()
	m.AfterInit()
	t.Cleanup(m.timer.Stop)
	a, first := nanotest.NewSession()
	b, second := nanotest.NewSession()
	msg := &UserMessage{Name: "A", Content: "test"}
	if err := m.Message(ctx, a, msg); err == nil {
		t.Fatal("allowed message before join")
	}
	for _, s := range []*session.Session{a, b} {
		resp, err := m.Join(ctx, s, nil)
		if err != nil || resp.Result != "success" || s.UID() != s.ID() {
			t.Fatalf("join: %v, %v", resp, err)
		}
	}
	members := second.FindResponseByRoute("onMembers").(*AllMembers)
	if len(members.Members) != 1 || members.Members[0] != a.ID() || first.FindResponseByRoute("onNewUser") == nil {
		t.Fatal("incorrect join events")
	}
	if _, err := m.Join(ctx, b, nil); err == nil {
		t.Fatal("duplicate join")
	}
	session.Lifetime.Close(a)
	if err := m.Message(ctx, b, msg); err != nil {
		t.Fatal(err)
	}
	var got UserMessage
	if err := json.Unmarshal(second.FindResponseByRoute("onMessage").([]byte), &got); err != nil {
		t.Fatal(err)
	}
	if first.FindResponseByRoute("onMessage") != nil || got != *msg {
		t.Fatal("wrong recipients")
	}
	session.Lifetime.Close(b)
	if m.rooms[testRoomID].group.Count() != 0 {
		t.Fatal("room did not drain")
	}
	st := &stats{}
	st.AfterInit()
	t.Cleanup(st.timer.Stop)
	if err := st.inbound(ctx, b, &pipeline.Message{Data: []byte("hi")}); err != nil {
		t.Fatal(err)
	}
	if err := st.outbound(ctx, b, &pipeline.Message{Data: []byte("bye")}); err != nil {
		t.Fatal(err)
	}
	if st.inboundBytes.Load() != 2 || st.outboundBytes.Load() != 3 {
		t.Fatal("wrong byte totals")
	}
}

type rejectingPeer struct{ *nanotest.NetworkEntity }

func (*rejectingPeer) Push(string, any) error { return errors.New("disconnected") }

func TestJoinFailuresLeaveMembershipUnchanged(t *testing.T) {
	old := env.Codec
	env.Codec = codec.JSON()
	t.Cleanup(func() { env.Codec = old })
	manager := NewRoomManager()
	peer := &rejectingPeer{NetworkEntity: nanotest.NewNetworkEntity()}
	for _, s := range []*session.Session{session.NewWithID(-1, peer), session.New(peer)} {
		if reply, err := manager.Join(t.Context(), s, nil); err == nil || reply != nil || manager.rooms[testRoomID].group.Count() != 0 {
			t.Fatalf("admitted failed join: %v %v", reply, err)
		}
	}
	room := manager.rooms[testRoomID]
	if err := room.group.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ := nanotest.NewSession()
	if reply, err := manager.Join(t.Context(), s, nil); err == nil || reply != nil || room.group.Count() != 0 {
		t.Fatal("closed room admitted user")
	}
}

func TestConcurrentTrafficCounters(t *testing.T) {
	var wg sync.WaitGroup
	st := new(stats)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			s, _ := nanotest.NewSession()
			<-start
			for range 100 {
				if err := st.inbound(t.Context(), s, &pipeline.Message{Data: []byte("in")}); err != nil {
					t.Error(err)
					return
				}
				if err := st.outbound(t.Context(), s, &pipeline.Message{Data: []byte("out")}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
	if st.inboundBytes.Load() != 1600 || st.outboundBytes.Load() != 2400 {
		t.Fatal("lost traffic updates")
	}
}
