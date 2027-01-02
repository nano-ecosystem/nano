//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/tests/e2e/client"
)

// TestOperatorChat runs before and after a controlled CloneSet replacement.
func TestOperatorChat(t *testing.T) {
	addr := envOr("E2E_OPERATOR_CHAT", "127.0.0.1:13250")
	if code, _, err := httpStatus("http://" + addr + "/web/"); err != nil || code != http.StatusOK {
		t.Fatalf("chat UI: status=%d error=%v", code, err)
	}
	ctx := testCtx(t, 10*time.Second)
	var peers [2]*client.Client
	for i := range peers {
		c, err := client.DialWS(ctx, "ws://"+addr+"/nano")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		peers[i] = c
		var reply struct {
			Code   *int
			Result string
		}
		if err = c.Request(ctx, "room.join", struct{}{}, &reply); err != nil || reply.Code == nil || *reply.Code != 0 || reply.Result != "success" {
			t.Fatalf("join %d: %+v %v", i, reply, err)
		}
	}
	msg := map[string]string{"name": "alice", "content": "operator smoke"}
	if err := peers[0].Notify("room.message", msg); err != nil {
		t.Fatal(err)
	}
	for i, c := range peers {
		data, err := c.WaitPush(ctx, "onMessage")
		var got struct{ Name, Content string }
		if err != nil || json.Unmarshal(data, &got) != nil || got.Name != msg["name"] || got.Content != msg["content"] {
			t.Fatalf("push %d: %+v %v", i, got, err)
		}
	}
}
