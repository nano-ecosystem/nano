package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nano-ecosystem/nano/pipeline"
	"github.com/nano-ecosystem/nano/session"
	"github.com/spf13/cobra"
)

func TestClusterFlagsAndMissingEndpoints(t *testing.T) {
	t.Setenv("NANO_NODE_ID", "bad")
	t.Setenv("NANO_MAX_CONNECTIONS", "overflow")
	t.Setenv("NANO_SINGLE_SESSION", "not-a-bool")
	edge := newEdgeCmd()
	for name, want := range map[string]string{"node-id": "2", "max-connections": "0", "single-session": "false"} {
		if edge.Flag(name).DefValue != want {
			t.Fatalf("wrong fallback for %s", name)
		}
	}
	t.Setenv("NANO_NODE_ID", "17")
	t.Setenv("NANO_MAX_CONNECTIONS", "300")
	t.Setenv("NANO_SINGLE_SESSION", "true")
	t.Setenv("NANO_LISTEN", "127.0.0.1:23451")
	edge = newEdgeCmd()
	for name, want := range map[string]string{"node-id": "17", "max-connections": "300", "single-session": "true", "listen": "127.0.0.1:23451"} {
		if edge.Flag(name).DefValue != want {
			t.Fatalf("missed environment setting for %s", name)
		}
	}
	for _, tc := range []struct {
		cmd  *cobra.Command
		args []string
		want string
	}{
		{newSeedCmd(), []string{"--listen="}, "seed listen"},
		{edge, []string{"--listen=127.0.0.1:23452", "--seed="}, "seed address"},
		{newEdgeCmd(), []string{"--listen="}, "edge listen"},
		{newEdgeCmd(), []string{"--client-addr=", "--seed=s"}, "client address"},
		{newChatCmd(), []string{"--listen="}, "chat listen"},
		{newChatCmd(), []string{"--seed="}, "seed address"},
	} {
		tc.cmd.SilenceUsage, tc.cmd.SilenceErrors = true, true
		tc.cmd.SetArgs(tc.args)
		if err := tc.cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s %v: %v", tc.cmd.Name(), tc.args, err)
		}
	}
	if edge.Flag("listen").Value.String() != "127.0.0.1:23452" {
		t.Fatal("flag did not override environment")
	}
}

func TestLoggingPreservesHandlerFailure(t *testing.T) {
	want := errors.New("denied")
	next := loggingMiddleware(func(context.Context, *session.Session, *pipeline.Message) error { return want })
	if err := next(t.Context(), session.New(nil), &pipeline.Message{Route: "test"}); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestDemoClusterMTLS(t *testing.T) {
	keys := []string{"NANO_CLUSTER_CA_FILE", "NANO_CLUSTER_CERT_FILE", "NANO_CLUSTER_KEY_FILE"}
	for _, k := range keys {
		t.Setenv(k, "")
	}
	for mask := 0; mask < 8; mask++ {
		for i, k := range keys {
			v := ""
			if mask&(1<<i) != 0 {
				v = "/tls/" + k
			}
			t.Setenv(k, v)
		}
		opt, err := demoMTLS()
		if mask == 0 && (err != nil || opt != nil) || mask == 7 && (err != nil || opt == nil) || mask > 0 && mask < 7 && err == nil {
			t.Fatalf("invalid option or fallback for mask %03b: %v", mask, err)
		}
	}
}
