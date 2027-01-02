package room

import (
	"encoding/json"
	"testing"

	"github.com/nano-ecosystem/nano/codec"
	"github.com/nano-ecosystem/nano/internal/env"
	"github.com/nano-ecosystem/nano/nanotest"
)

func TestShardMembership(t *testing.T) {
	old := env.Codec
	env.Codec = codec.JSON()
	t.Cleanup(func() { env.Codec = old })
	a, first := nanotest.NewSession()
	b, second := nanotest.NewSession()
	if err := roomService.JoinRoom(t.Context(), a, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { OnSessionClosed(a) })
	if err := roomService.JoinRoom(t.Context(), a, nil); err == nil {
		t.Fatal("duplicate join")
	}
	if err := roomService.JoinRoom(t.Context(), b, nil); err != nil {
		t.Fatal(err)
	}
	OnSessionClosed(b)
	msg := &SyncMessage{Name: "A", Content: "hi"}
	if err := roomService.SyncMessage(t.Context(), a, msg); err != nil {
		t.Fatal(err)
	}
	var got SyncMessage
	if err := json.Unmarshal(first.FindResponseByRoute("onMessage").([]byte), &got); err != nil {
		t.Fatal(err)
	}
	if got != *msg || second.FindResponseByRoute("onMessage") != nil {
		t.Fatal("incorrect recipients")
	}
}

func TestClosedShardRejectsWork(t *testing.T) {
	r := newChatRoomService()
	s, entity := nanotest.NewSession()
	if err := r.JoinRoom(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.group.Close(); err != nil {
		t.Fatal(err)
	}
	r.userDisconnected(s)
	if err := r.JoinRoom(t.Context(), s, nil); err == nil {
		t.Fatal("closed shard accepted member")
	}
	if err := r.SyncMessage(t.Context(), s, &SyncMessage{}); err == nil || entity.FindResponseByRoute("onMessage") != nil || r.group.Count() != 0 {
		t.Fatal("closed shard delivered a message")
	}
}
