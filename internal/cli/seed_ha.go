package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nano-ecosystem/nano/internal/devcert"
)

func supportedStore(name string) bool {
	switch name {
	case "etcd", "postgres", "mysql", "tidb":
		return true
	}
	return false
}

func (m *Manifest) endpoints() map[string]string {
	seeds := map[string]string{}
	for _, n := range m.Nodes {
		if n.Role == RoleSeed {
			seeds[n.Name] = n.ServiceAddr
		}
	}
	return seeds
}

func (m *Manifest) validateHA() error {
	seeds := m.endpoints()
	if m.SeedStore == "" && m.ClusterID == "" && len(seeds) <= 1 {
		return nil
	}
	if m.Mode != "cluster" || len(seeds) < 2 || len(seeds) > 32 || !supportedStore(m.SeedStore) || !validHAID(m.ClusterID) {
		return errors.New("seed HA needs cluster mode, cluster_id, seed_store (etcd, postgres, mysql or tidb) and 2–32 dedicated Seeds")
	}
	commands := map[string]string{RoleSeed: "./cmd/seed", RoleEdge: "./cmd/edge", RoleDomain: "./cmd/room"}
	for _, n := range m.Nodes {
		want := commands[n.Role]
		if want == "" || n.Cmd != want || !validHAID(n.Name) || len(n.Args) > 0 || len(n.Env) > 0 || n.HealthAddr == "" || n.ServiceAddr == "" {
			return fmt.Errorf("seed HA requires an unmodified cluster command, explicit addresses and no overrides on %s", n.Name)
		}
		if n.Role != RoleEdge && n.NodeID != 0 || (n.Role == RoleEdge) != (n.ClientAddr != "") || n.Role == RoleEdge && (n.NodeID == 0 || n.NodeID >= 1024) {
			return fmt.Errorf("seed HA requires a client address and unique node_id (1–1023) only on Edge nodes: %s", n.Name)
		}
		for _, addr := range []string{n.ServiceAddr, n.ClientAddr, n.HealthAddr} {
			if addr == "" {
				continue
			}
			host, port, err := net.SplitHostPort(addr)
			p, e := strconv.ParseUint(port, 10, 16)
			if err != nil || e != nil || p == 0 || !devcert.LocalHost(host) {
				return fmt.Errorf("seed HA development requires explicit loopback addresses: %s", n.Name)
			}
		}
		if n.Role == RoleSeed {
			if len(n.DependsOn) != 0 {
				return errors.New("HA Seeds must start independently")
			}
			continue
		}
		for id := range seeds {
			if !slices.Contains(n.DependsOn, id) {
				return fmt.Errorf("seed HA: %s must depend on every Seed", n.Name)
			}
		}
	}
	return nil
}

func validHAID(id string) bool {
	return id != "" && len(id) <= 255 && strings.TrimSpace(id) == id && utf8.ValidString(id) && !strings.ContainsAny(id, "\x00\r\n")
}

func (r *devRunner) prepareHA(m *Manifest) error {
	r.ha = nil
	if err := m.validateHA(); err != nil {
		return err
	}
	if m.SeedStore == "" {
		return nil
	}
	if !r.opts.mtls || r.opts.docker || len(r.onlySet) > 0 {
		return errors.New("seed HA requires nano dev --mtls without --only or --docker")
	}
	if strings.TrimSpace(os.Getenv("NANO_SEED_DSN")) == "" {
		return errors.New("seed HA requires NANO_SEED_DSN in the launch environment")
	}
	for _, n := range m.Nodes {
		main, err := os.ReadFile(filepath.Join(r.projectDir, n.Cmd, "main.go"))
		if err != nil || !bytes.Contains(main, []byte("nano.WithSeedHA(")) || bytes.Contains(main, []byte("nano.WithSeedAddr(")) {
			return fmt.Errorf("HA template required on %s", n.Name)
		}
	}
	store, err := os.ReadFile(filepath.Join(r.projectDir, "cmd", "seed", "store.go"))
	if err != nil || !bytes.Contains(store, []byte("const backend = "+strconv.Quote(m.SeedStore))) {
		return errors.New("seed HA backend does not match generated Seed command")
	}
	endpoints, err := json.Marshal(m.endpoints())
	if err != nil {
		return err
	}
	r.ha = []string{"NANO_CLUSTER_ID=" + m.ClusterID, "NANO_SEED_BACKEND=" + m.SeedStore, "NANO_SEED_ENDPOINTS=" + string(endpoints)}
	return nil
}

// Never propagate a writer connection to the compiler, Edge or Domain.
func (r *devRunner) processEnv(role string) []string {
	env := os.Environ()
	if r.ha == nil {
		return slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(strings.ToUpper(e), "NANO_SEED_DSN=") })
	}
	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(strings.ToUpper(e), "NANO_") })
	if role != "" {
		env = append(env, r.ha...)
	}
	if role == RoleSeed {
		env = append(env, "NANO_SEED_DSN="+os.Getenv("NANO_SEED_DSN"))
	}
	return env
}

func haProbeClient() *http.Client {
	return &http.Client{
		Timeout: time.Second, Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Standbys deliberately return 503 from /readyz. Check every identity
// and require one confirmed leader before starting any dependent.
func waitHA(ctx context.Context, nodes []NodeSpec, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := haProbeClient()
	defer client.CloseIdleConnections()
	for {
		seen, leaders := 0, 0
		for _, n := range nodes {
			s, err := fetchStatsSnapshot(ctx, client, "http://"+n.HealthAddr+"/stats")
			if err != nil || s.Seed == nil || s.Label != n.Name || s.ServiceAddr != n.ServiceAddr || s.Role != RoleSeed || !s.ClusterMTLS {
				continue
			}
			switch s.Seed.Peers[n.Name] {
			case "leader":
				if s.Ready && !s.Seed.Stale && s.Seed.Leader == n.Name && s.Seed.Epoch != 0 {
					seen++
					leaders++
				}
			case "standby":
				if !s.Ready && s.Seed.Leader == "" {
					seen++
				}
			}
		}
		if seen == len(nodes) && leaders == 1 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("seed HA: expected one mTLS leader and %d standbys: %w", len(nodes)-1, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Individual /readyz checks can pass while an Edge is still missing a
// newly registered Room. Do not announce a usable project at that point.
func coherentHA(nodes []NodeSpec, states map[string]*nodeStatsSnapshot) bool {
	peers := 0
	seeds := map[string]bool{}
	for _, n := range nodes {
		if n.Role == RoleSeed {
			seeds[n.Name] = true
		} else {
			peers++
		}
	}
	var first *nodeStatsSnapshot
	for _, n := range nodes {
		if n.Role == RoleSeed {
			continue
		}
		s := states[n.Name]
		if s == nil || !s.Ready || !s.ClusterMTLS || s.Role != n.Role || s.Label != n.Name || s.ServiceAddr != n.ServiceAddr || s.ClusterMembers != peers-1 {
			return false
		}
		v := s.Seed
		if v == nil || v.Stale || !seeds[v.Leader] || v.Epoch == 0 || v.Revision == 0 || v.MembershipDigest == "" {
			return false
		}
		if first == nil {
			first = s
		}
		if u := first.Seed; v.Leader != u.Leader || v.Epoch != u.Epoch || v.Revision != u.Revision || v.MembershipDigest != u.MembershipDigest {
			return false
		}
		if n.Role == RoleEdge && !slices.Contains(s.RemoteServices, "room") || n.Role == RoleDomain && !slices.Contains(s.LocalServices, "room") {
			return false
		}
	}
	return true
}

func waitForRoutes(ctx context.Context, nodes []NodeSpec, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := haProbeClient()
	defer client.CloseIdleConnections()
	for {
		states := map[string]*nodeStatsSnapshot{}
		for _, n := range nodes {
			if n.Role != RoleSeed {
				states[n.Name], _ = fetchStatsSnapshot(ctx, client, "http://"+n.HealthAddr+"/stats")
			}
		}
		if coherentHA(nodes, states) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("seed HA: membership or Room routes did not converge: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
