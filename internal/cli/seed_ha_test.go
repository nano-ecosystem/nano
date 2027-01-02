package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nano-ecosystem/nano/cluster"
)

func TestMultiSeedNeedsAuthority(t *testing.T) {
	m := &Manifest{Name: "demo", Mode: "cluster", Serializer: "json", Nodes: []NodeSpec{
		{Name: "a", Role: RoleSeed, Cmd: "./cmd/seed", ServiceAddr: "127.0.0.1:22000"},
		{Name: "b", Role: RoleSeed, Cmd: "./cmd/seed", ServiceAddr: "127.0.0.1:22001"},
	}}
	if err := m.Validate(); err == nil {
		t.Fatal("two independent Seeds allowed")
	}
	m.Nodes = m.Nodes[:1]
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSeedHAInit(t *testing.T) {
	for _, backend := range []string{"etcd", "mysql", "tidb", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			var stderr bytes.Buffer
			work := t.TempDir()
			app := &App{Stdout: io.Discard, Stderr: &stderr, WorkDir: work}
			if app.Run([]string{"init", "-t", "cluster", "--seed-store", backend, "demo"}) != 0 {
				t.Fatal(stderr.String())
			}
			app.WorkDir = filepath.Join(work, "demo")
			path := filepath.Join(app.WorkDir, ManifestFilename)
			m, err := LoadManifest(path)
			if err != nil {
				t.Fatal(err)
			}
			raw := string(MarshalManifest(m))
			if len(m.Nodes) != 5 || !strings.Contains(raw, "seed_store: "+backend) || !strings.Contains(raw, "cluster_id: demo") || strings.Contains(raw, "DSN") {
				t.Fatalf("manifest: %s", raw)
			}
			for _, pair := range [][2]string{
				{"cluster_id: demo", "cluster_id: ''"},
				{"seed_store: " + backend, "seed_store: other"},
				{"seed_store: " + backend, "seed_store: " + backend + "\nseed_store: " + backend},
				{"mode: cluster", "mode: unified"},
				{"role: seed", "role: unified"},
				{"node_id: 1", "node_id: 0"},
				{"cmd: ./cmd/seed", "cmd: ./cmd/edge"},
				{"name: seed-a", "name: seed-b"},
			} {
				test := strings.Replace(raw, pair[0], pair[1], 1)
				bad, err := ParseManifest([]byte(test))
				if err == nil && bad.Validate() == nil {
					t.Fatalf("accepted %v", pair)
				}
			}
			for _, role := range []string{"seed", "edge", "room"} {
				b, err := os.ReadFile(filepath.Join(app.WorkDir, "cmd", role, "main.go"))
				if err != nil || !bytes.Contains(b, []byte("WithSeedHA")) || bytes.Contains(b, []byte("WithSeedAddr(")) {
					t.Fatalf("wrong %s template", role)
				}
			}
			t.Setenv("NANO_SEED_DSN", "")
			for _, args := range [][]string{{"dev"}, {"dev", "--docker"}, {"dev", "--mtls"}, {"add", "node", "--role", "domain", "more"}} {
				stderr.Reset()
				if app.Run(args) == 0 || !strings.Contains(stderr.String(), "HA") {
					t.Fatalf("%v: %s", args, stderr.String())
				}
			}
			if _, err := os.Stat(filepath.Join(app.WorkDir, ".nano")); !os.IsNotExist(err) {
				t.Fatal("wrote files before validation")
			}
		})
	}
}

func TestSeedHARejectUnsupported(t *testing.T) {
	a := &App{WorkDir: t.TempDir(), Stdout: io.Discard, Stderr: io.Discard}
	for _, args := range [][]string{{"init", "--seed-store", "etcd", "demo"}, {"init", "-t", "cluster", "--seed-store", "auto", "demo"}} {
		if a.Run(args) == 0 {
			t.Fatal(args)
		}
	}
	if _, err := os.Stat(filepath.Join(a.WorkDir, "demo")); !os.IsNotExist(err) {
		t.Fatal("created unusable project")
	}
}

func TestHASnapshotBarrier(t *testing.T) {
	edge := NodeSpec{Name: "edge", Role: RoleEdge, ServiceAddr: "127.0.0.1:24600"}
	room := NodeSpec{Name: "room", Role: RoleDomain, ServiceAddr: "127.0.0.1:24601"}
	seed := NodeSpec{Name: "candidate", Role: RoleSeed}
	nodes := []NodeSpec{edge, room, seed}
	snap := func(n NodeSpec) nodeStatsSnapshot {
		return nodeStatsSnapshot{Ready: true, Role: n.Role, ClusterMTLS: true, Label: n.Name, ServiceAddr: n.ServiceAddr, ClusterMembers: 1, Seed: &cluster.SeedStatus{Leader: seed.Name, Epoch: 1, Revision: 2, MembershipDigest: "digest"}}
	}
	for _, edit := range []func(*nodeStatsSnapshot){
		func(s *nodeStatsSnapshot) { s.RemoteServices = nil },
		func(s *nodeStatsSnapshot) { s.ClusterMembers = 0 },
		func(s *nodeStatsSnapshot) { s.Seed.Revision = 1 },
		func(s *nodeStatsSnapshot) { s.Seed.Stale = true },
		func(s *nodeStatsSnapshot) { s.Seed.MembershipDigest = "different" },
		func(s *nodeStatsSnapshot) { s.Seed.Leader = "other" },
		func(s *nodeStatsSnapshot) { s.Seed.Epoch = 2 },
		func(s *nodeStatsSnapshot) { s.Role = RoleDomain },
		func(s *nodeStatsSnapshot) { s.ClusterMTLS = false },
		func(s *nodeStatsSnapshot) { s.Label = "unexpected" },
	} {
		a, b := snap(edge), snap(room)
		a.RemoteServices = []string{"room"}
		b.LocalServices = []string{"room"}
		states := map[string]*nodeStatsSnapshot{edge.Name: &a, room.Name: &b}
		if !coherentHA(nodes, states) {
			t.Fatal("rejected fresh topology")
		}
		edit(&a)
		if coherentHA(nodes, states) {
			t.Fatal("announced incomplete topology")
		}
	}
}

func TestHACredentialsAndStandby(t *testing.T) {
	t.Setenv("NANO_SEED_DSN", "private")
	t.Setenv("NANO_SEED_ADDR", "legacy")
	r := &devRunner{ha: []string{"NANO_CLUSTER_ID=demo"}}
	for _, role := range []string{"", RoleEdge, RoleSeed, RoleDomain} {
		env := r.processEnv(role)
		if slices.Contains(env, "NANO_SEED_DSN=private") != (role == RoleSeed) || slices.Contains(env, "NANO_SEED_ADDR=legacy") {
			t.Fatal("wrong credentials")
		}
	}
	a := NodeStatsReport{Node: "a", Role: RoleSeed, Healthy: true, Ready: true, Seed: &cluster.SeedStatus{Leader: "a", Epoch: 1}}
	b := NodeStatsReport{Node: "b", Role: RoleSeed, Healthy: true, Status: "standby"}
	broken := a
	broken.Status = "error"
	stale := a
	stale.Seed = &cluster.SeedStatus{Stale: true}
	if topologyReady([]NodeStatsReport{broken}) || topologyReady([]NodeStatsReport{stale}) || !topologyReady([]NodeStatsReport{a, b}) || topologyReady([]NodeStatsReport{b}) || topologyReady([]NodeStatsReport{a, a}) {
		t.Fatal("unexpected leader count")
	}
}
