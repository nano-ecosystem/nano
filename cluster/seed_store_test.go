package cluster_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/internal/seed"
)

// A provider can implement the public contract without referring to internal
// types. Force a renewal between the candidate's read and conditional write.
type racingProvider struct {
	stored cluster.SeedRecord
	calls  int
}

func (s *racingProvider) Read(context.Context, string) (cluster.SeedRecord, error) {
	r := s.stored
	r.Snapshot = bytes.Clone(r.Snapshot)
	return r, nil
}

func (s *racingProvider) CompareAndSwap(_ context.Context, expected cluster.SeedVersion, next cluster.SeedRecord) (bool, error) {
	s.calls++
	if s.calls == 2 {
		s.stored.Renewal++
	}
	if s.stored.Version != expected {
		return false, nil
	}
	next.Snapshot = bytes.Clone(next.Snapshot)
	s.stored = next
	return true, nil
}

func TestProviderFencesSnapshotOnRenewal(t *testing.T) {
	provider := &racingProvider{stored: cluster.SeedRecord{Version: cluster.SeedVersion{Cluster: "Arena"}}}
	var store cluster.SeedStore = provider
	c, err := seed.New(store, "Arena", "a", 6*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := c.Campaign(ctx); err != nil {
		t.Fatal(err)
	}
	r, active := c.Current()
	if !active || r.Owner != "a" || r.Epoch != 1 {
		t.Fatal("campaign failed")
	}
	if err := c.Apply(ctx, r.Version, []byte("stale")); !errors.Is(err, seed.ErrFenced) {
		t.Fatal(err)
	}
	if _, active := c.Current(); active || provider.calls != 2 || provider.stored.Revision != 0 || len(provider.stored.Snapshot) != 0 {
		t.Fatal("conflict was retried or published")
	}
}
