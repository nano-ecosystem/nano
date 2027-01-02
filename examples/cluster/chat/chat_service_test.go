package chat

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nano-ecosystem/nano/codec"
	"github.com/nano-ecosystem/nano/examples/cluster/protocol"
	"github.com/nano-ecosystem/nano/internal/env"
	"github.com/nano-ecosystem/nano/nanotest"
	"github.com/nano-ecosystem/nano/session"
)

type roomPeer struct {
	*nanotest.NetworkEntity
	syncUID  int64
	statsUID int64
	fail     error
}

func (p *roomPeer) Sync(uid int64, _ map[string]any) error {
	p.syncUID = uid
	return errors.New("edge unavailable")
}

func (p *roomPeer) Notify(route string, v any) error {
	if route != "TopicService.Stats" {
		return errors.New("wrong stats route")
	}
	p.statsUID = v.(*protocol.MasterStats).Uid
	return p.fail
}

func TestJoinStatsAndCleanup(t *testing.T) {
	oldCodec, oldService := env.Codec, roomService
	env.Codec, roomService = codec.JSON(), newRoomService()
	t.Cleanup(func() { env.Codec, roomService = oldCodec, oldService })
	a, first := nanotest.NewSession()
	peer := &roomPeer{NetworkEntity: nanotest.NewNetworkEntity()}
	b := session.New(peer)
	if err := roomService.JoinRoom(t.Context(), a, &protocol.JoinRoomRequest{}); !errors.Is(err, session.ErrInvalidUID) || roomService.group.Count() != 0 {
		t.Fatalf("invalid user admitted: %v", err)
	}
	for i, s := range []*session.Session{a, b} {
		req := &protocol.JoinRoomRequest{MasterUid: int64(i + 1), Nickname: "guest"}
		if err := roomService.JoinRoom(t.Context(), s, req); err != nil || s.UID() != req.MasterUid {
			t.Fatalf("join: %v", err)
		}
	}
	// This demo logs a failed sync but continues serving the room.
	if peer.syncUID != 2 || roomService.group.Count() != 2 || first.FindResponseByRoute("onNewUser") == nil {
		t.Fatal("join or edge sync missing")
	}
	msg := &SyncMessage{Name: "guest", Content: "hi"}
	peer.fail = errors.New("stats unavailable")
	if err := roomService.SyncMessage(t.Context(), b, msg); !errors.Is(err, peer.fail) || first.FindResponseByRoute("onMessage") != nil {
		t.Fatalf("broadcast despite failed stats: %v", err)
	}
	peer.fail = nil
	OnSessionClosed(a)
	if err := roomService.SyncMessage(t.Context(), b, msg); err != nil {
		t.Fatal(err)
	}
	var got SyncMessage
	if err := json.Unmarshal(peer.FindResponseByRoute("onMessage").([]byte), &got); err != nil || got != *msg || peer.statsUID != b.UID() || first.FindResponseByRoute("onMessage") != nil {
		t.Fatalf("wrong broadcast or stats: %+v, %v", got, err)
	}
	OnSessionClosed(b)
	if roomService.group.Count() != 0 {
		t.Fatal("stale recipient")
	}
}

func TestJoinClosedRoom(t *testing.T) {
	old := env.Codec
	env.Codec = codec.JSON()
	t.Cleanup(func() { env.Codec = old })
	r := newRoomService()
	if err := r.group.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ := nanotest.NewSession()
	if err := r.JoinRoom(t.Context(), s, &protocol.JoinRoomRequest{MasterUid: 1}); err == nil || r.group.Count() != 0 {
		t.Fatal("closed room accepted join")
	}
}
