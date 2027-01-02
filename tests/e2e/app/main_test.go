package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster/clusterpb"
	"github.com/nano-ecosystem/nano/nanotest"
)

func TestConfigPrecedence(t *testing.T) {
	args, flags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = args, flags })
	os.Args = []string{"e2e-server", "-label=from-flag", "-node-id=17"}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	t.Setenv("NANO_ROLE", "room")
	t.Setenv("NANO_LABEL", "from-env")
	t.Setenv("NANO_NODE_ID", "11")
	t.Setenv("NANO_USE_DICT", "true")
	t.Setenv("NANO_TLS_SELF_SIGNED", "invalid")
	t.Setenv("NANO_RPC_TIMEOUT", "no units")
	t.Setenv("NANO_HEARTBEAT", "1400ms")
	t.Setenv("NANO_MAX_CONNECTIONS", "9223372036854775808")
	t.Setenv("NANO_WRITE_BACKLOG", "45")
	cfg := parseConfig()
	if cfg.role != "room" || cfg.label != "from-flag" || cfg.nodeID != 17 || !cfg.useDict || cfg.heartbeat != 1400*time.Millisecond || cfg.writeBacklog != 45 {
		t.Fatalf("configuration precedence: %+v", cfg)
	}
	if cfg.tlsSelfSigned || cfg.rpcTimeout != 3*time.Second || cfg.maxConnections != 0 {
		t.Fatalf("invalid values did not fall back: %+v", cfg)
	}
}

func TestUnknownRoleRejected(t *testing.T) {
	if os.Getenv("NANO_TEST_UNKNOWN_ROLE") == "1" {
		os.Args = []string{"e2e-server"}
		main()
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUnknownRoleRejected$")
	cmd.Env = append(os.Environ(), "NANO_ROLE=invalid", "NANO_TEST_UNKNOWN_ROLE=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "unknown role: invalid") {
		t.Fatalf("unexpected failure: %v: %s", err, out)
	}
}

func TestServerCertificate(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, dir)
	}
	cert, key, err := generateSelfSignedCert()
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "standalone-tls", "gate-2"} {
		if err := pair.Leaf.VerifyHostname(host); err != nil {
			t.Fatal(err)
		}
	}
	if pair.Leaf.VerifyHostname("unrelated.example") == nil {
		t.Fatal("unrelated hostname accepted")
	}
}

func TestStableShardDuringMembershipChanges(t *testing.T) {
	s, _ := nanotest.NewSession()
	a, b := &clusterpb.MemberInfo{ServiceAddr: "a"}, &clusterpb.MemberInfo{ServiceAddr: "b"}
	members := []*clusterpb.MemberInfo{b, a}
	if deterministicShardRoute("", s, nil) != nil {
		t.Fatal("empty membership selected a shard")
	}
	if got := deterministicShardRoute("", s, members); got != []*clusterpb.MemberInfo{a, b}[s.ID()%2] {
		t.Fatal("anonymous session not routed by SID")
	}
	if err := s.Bind(3); err != nil {
		t.Fatal(err)
	}
	if deterministicShardRoute("", s, members) != b || members[0] != b || deterministicShardRoute("", s, members[1:]) != a {
		t.Fatal("UID routing mutated or retained stale membership")
	}
}
