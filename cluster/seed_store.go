package cluster

import (
	"context"

	"github.com/nano-ecosystem/nano/internal/seed"
)

// SeedVersion is the full comparison token for one cluster. Cluster, Owner
// and Boot identify an exact namespace, candidate and process incarnation.
// Epoch and Revision survive release and expiry. Renewal belongs to one epoch.
// Providers must preserve string bytes. The three uint64 counters are
// limited to the nonnegative range of signed 64-bit integers.
type SeedVersion = seed.Version

// SeedRecord pairs a Version with an opaque membership Snapshot. Never store
// the snapshot separately from its version without an atomic transaction.
// A snapshot contains control-plane metadata, not application state.
type SeedRecord = seed.Record

// SeedStore is the provider contract for storage-fenced Seed authority.
// Unlike Discovery it does not replace Seed. Only Seed processes need the
// store. The application owns the provider and its database connections.
//
// The interface alone does not enable automatic failover. Do not run several
// legacy Seeds against a common client endpoint.
type SeedStore interface {
	// Read returns a linearizable, caller-owned record. For an absent namespace,
	// return a zero record with Version.Cluster set to the exact argument.
	// Never translate an unavailable store or an uncertain read into absence.
	Read(ctx context.Context, clusterID string) (SeedRecord, error)

	// CompareAndSwap replaces the record only if its entire current version
	// equals expected and any required native lease is live. Check both in
	// the same transaction as the write. Use a conditional create for the
	// first grant. Never retain references to next or change the namespace.
	// Return true, nil only after a durable commit, false, nil on a definite
	// conflict and a non-nil error on failure or an ambiguous outcome.
	CompareAndSwap(ctx context.Context, expected SeedVersion, next SeedRecord) (bool, error)
}
