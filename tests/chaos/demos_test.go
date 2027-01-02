//go:build chaos && (linux || darwin)

package chaos

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/tests/e2e/client"
)

func TestCustomRouteProcesses(t *testing.T) {
	bin := buildFixture(t, "../../examples/customroute")
	start := func(role string, args ...string) *process {
		t.Helper()
		n := newNode(t, role, "", 0)
		flags := []string{role, "--listen", n.service, "--health-addr", n.health}
		if role == "seed" {
			n.client = n.reserve(t)
			flags = append(flags, "--web-addr", n.client)
		}
		if role == "edge" {
			flags = append(flags, "--client-addr", n.client, "--transport", "tcp")
		}
		p := n.launch(t, "", bin, append(flags, args...)...)
		p.waitReady(t)
		return p
	}
	seed := start("seed")
	assertDemoIndex(t, seed, seed.client, "/web/", "../../examples/customroute/onemaster/web/index.html")
	room := start("chat", "--seed", seed.service)
	edge := start("edge", "--seed", seed.service)
	edge.wait(t, "registered room", func(s cluster.StatsSnapshot) bool {
		return slices.Contains(s.RemoteServices, "ChatRoomService")
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := client.DialTCP(ctx, edge.client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var reply struct{ Code *int }
	if err := conn.Request(ctx, "RegisterService.Login", map[string]string{"nickname": "hi"}, &reply); err != nil || reply.Code == nil || *reply.Code != 0 {
		t.Fatalf("login: %+v %v", reply, err)
	}
	room.wait(t, "joined room", func(s cluster.StatsSnapshot) bool { return s.ActiveSessions == 1 })
	if err := conn.Notify("ChatRoomService.SyncMessage", map[string]string{"name": "hi", "content": "shard echo"}); err != nil {
		t.Fatal(err)
	}
	data, err := conn.WaitPush(ctx, "onMessage")
	var echo struct{ Name, Content string }
	if err != nil || json.Unmarshal(data, &echo) != nil || echo.Name != "hi" || echo.Content != "shard echo" {
		t.Fatalf("unexpected forwarded message: %+v %v", echo, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*process{edge, room} {
		p.wait(t, "session cleanup", func(s cluster.StatsSnapshot) bool {
			return s.ActiveSessions == 0 && s.Connections == 0 && s.SchedulerQueueDepth == 0
		})
	}
}

func TestTadpoleProcess(t *testing.T) {
	const dir = "../../examples/demo/tadpole"
	bin := buildFixture(t, dir)
	n := newNode(t, "tadpole", "tadpole", 0)
	// A collision must be reported and terminate the child, not appear ready.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--addr", n.service)
	cmd.Dir = dir
	cmd.Env = []string{"GORACE=halt_on_error=1 atexit_sleep_ms=0"}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err == nil || !bytes.Contains(out, []byte("start client listener")) || !bytes.Contains(out, []byte(n.service)) {
		t.Fatalf("missing listener error: %v: %s", err, out)
	}
	p := n.launch(t, dir, bin, "--addr", n.service)
	assertDemoIndex(t, p, n.service, "/static/", filepath.Join(dir, "static", "index.html"))
	conn, err := client.DialWS(ctx, "ws://"+n.service+"/")
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestChatProcess(t *testing.T) {
	const dir = "../../examples/demo/chat"
	bin := buildFixture(t, dir)
	n := newNode(t, "chat", "chat", 0)
	p := n.launch(t, dir, bin, "--addr", n.service)
	assertDemoIndex(t, p, n.service, "/web/", filepath.Join(dir, "web", "index.html"))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var peers [2]*client.Client
	for i := range peers {
		conn, err := client.DialWS(ctx, "ws://"+n.service+"/nano")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		peers[i] = conn
		var reply struct {
			Code   *int
			Result string
		}
		if err := conn.Request(ctx, "room.join", struct{}{}, &reply); err != nil || reply.Code == nil || *reply.Code != 0 || reply.Result != "success" {
			t.Fatalf("peer %d join: %+v %v", i, reply, err)
		}
	}
	msg := map[string]string{"name": "alice", "content": "hello"}
	if err := peers[0].Notify("room.message", msg); err != nil {
		t.Fatal(err)
	}
	for i, peer := range peers {
		data, err := peer.WaitPush(ctx, "onMessage")
		var got struct{ Name, Content string }
		if err != nil || json.Unmarshal(data, &got) != nil || got.Name != msg["name"] || got.Content != msg["content"] {
			t.Fatalf("peer %d broadcast: %+v %v", i, got, err)
		}
	}
}

func assertDemoIndex(t *testing.T, p *process, addr, path, file string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	index, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Timeout: time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer httpClient.CloseIdleConnections()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("asset endpoint not ready")
		case <-p.done:
			t.Fatalf("demo stopped: %v", p.err)
		case <-time.After(50 * time.Millisecond):
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(index)+1)))
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(body, index) {
			t.Fatalf("wrong index: status=%d length=%d error=%v", resp.StatusCode, len(body), err)
		}
		return
	}
}
