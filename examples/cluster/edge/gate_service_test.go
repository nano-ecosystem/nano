package edge

import (
	"errors"
	"testing"

	"github.com/nano-ecosystem/nano/examples/cluster/protocol"
	"github.com/nano-ecosystem/nano/nanotest"
	"github.com/nano-ecosystem/nano/session"
)

type loginPeer struct {
	*nanotest.NetworkEntity
	request *protocol.NewUserRequest
	fail    error
}

func (p *loginPeer) Notify(route string, value any) error {
	if route != "TopicService.NewUser" {
		return errors.New("wrong registration route")
	}
	p.request = value.(*protocol.NewUserRequest)
	return p.fail
}

func TestLoginForwardsIdentity(t *testing.T) {
	svc := newBindService()
	peer := &loginPeer{NetworkEntity: nanotest.NewNetworkEntity()}
	s := session.New(peer)
	for i, name := range []string{"one", "two"} {
		reply, err := svc.Login(t.Context(), s, &LoginRequest{Nickname: name})
		if err != nil || reply == nil || reply.Code != 0 || peer.request == nil || peer.request.GateUid != int64(i+1) || peer.request.Nickname != name {
			t.Fatalf("registration: %+v %+v %v", reply, peer.request, err)
		}
	}
	peer.fail = errors.New("seed unavailable")
	if reply, err := svc.Login(t.Context(), s, &LoginRequest{}); reply != nil || !errors.Is(err, peer.fail) {
		t.Fatalf("failed login: %+v %v", reply, err)
	}
	if err := svc.BindChatServer(t.Context(), s, nil); err == nil || err.Error() != "not implemented" {
		t.Fatalf("placeholder: %v", err)
	}
}
