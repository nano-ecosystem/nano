// Package seed implements Nano's internal storage-fenced election protocol.
// It is independent of legacy Seed registration and the game scheduler.
package seed

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrFenced indicates that this operation has no confirmed authority.
	ErrFenced = errors.New("seed: no matching grant")
	// ErrBusy tells the coordinator to defer concurrent control-plane work.
	ErrBusy    = errors.New("seed: control-plane operation in progress")
	errInvalid = errors.New("seed: invalid or exhausted authority record")
)

// Version identifies an exact state in one cluster. Epoch and Revision must
// survive release, lease expiry and restarts. Renewal is scoped to one epoch.
type Version struct {
	Cluster, Owner, Boot     string
	Epoch, Renewal, Revision uint64
}

// Record carries the committed membership snapshot, not game state.
type Record struct {
	Version
	Snapshot []byte
}

const maxSnapshot = 512 << 10

// Store provides a linearizable read and a single atomic fenced write.
// A missing cluster reads as a zero Record with only Cluster populated.
// CompareAndSwap must match every field of the expected Version and the
// provider's live lease (if any) in the SAME transaction that replaces the
// snapshot. A conflict returns false, nil. Errors include unknown outcomes.
// Implementations must not alias buffers, use stale reads or retry blindly.
type Store interface {
	Read(context.Context, string) (Record, error)
	CompareAndSwap(context.Context, Version, Record) (bool, error)
}

type grant struct {
	record Record
	until  time.Time
}

// Candidate represents one process incarnation. It serializes control-plane
// changes and never holds a lock needed by Current during storage I/O.
type Candidate struct {
	store             Store
	cluster, id, boot string
	lease             time.Duration
	busy              atomic.Bool
	active            atomic.Pointer[grant]
	observed          Version
	since             time.Time
}

// New creates a standby. The caller drives election and renewal off the game
// scheduler. Each new process must construct its own candidate.
func New(store Store, cluster, id string, lease time.Duration) (*Candidate, error) {
	if store == nil || strings.TrimSpace(cluster) == "" || strings.TrimSpace(id) == "" || lease <= 0 {
		return nil, errors.New("seed: store, cluster, candidate ID and positive lease required")
	}
	return &Candidate{store: store, cluster: cluster, id: id, boot: uuid.NewString(), lease: lease}, nil
}

// Current reports a local observation, never a substitute for fencing a write.
func (c *Candidate) Current() (Record, bool) {
	g := c.active.Load()
	if g == nil || !time.Now().Before(g.until) {
		return Record{}, false
	}
	r := g.record
	r.Snapshot = bytes.Clone(r.Snapshot)
	return r, true
}

func (r Record) valid(cluster string) bool {
	if r.Cluster != cluster || r.Epoch > math.MaxInt64 || r.Revision > math.MaxInt64 || r.Renewal > math.MaxInt64 || len(r.Snapshot) > maxSnapshot {
		return false
	}
	if r.Epoch == 0 && (r.Revision != 0 || len(r.Snapshot) != 0) {
		return false
	}
	if r.Owner == "" {
		return r.Boot == "" && r.Renewal == 0
	}
	return r.Boot != "" && r.Epoch != 0 && r.Renewal != 0
}

// Campaign attempts takeover after observing unchanged ownership and renewal
// for a lease interval. Elapsed time only permits an attempt. The store CAS,
// not a local clock, decides the winner.
func (c *Candidate) Campaign(ctx context.Context) error {
	if !c.busy.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer c.busy.Store(false)
	start := time.Now()
	if g := c.active.Load(); g != nil && start.Before(g.until) {
		return ErrBusy
	}
	c.active.Store(nil)
	until := start.Add(c.lease)
	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	r, err := c.store.Read(ctx, c.cluster)
	if err != nil {
		c.since = time.Time{}
		return err
	}
	if !r.valid(c.cluster) || r.Epoch == math.MaxInt64 {
		c.since = time.Time{}
		return errInvalid
	}
	if r.Owner != "" {
		// Membership commits do not count as renewals. Still compare their
		// revision in the transaction to prevent replacing a newer snapshot.
		token := r.Version
		token.Revision = 0
		if token != c.observed || c.since.IsZero() {
			c.observed, c.since = token, time.Now()
		}
		if time.Since(c.since) < c.lease {
			return ErrFenced
		}
	}
	c.since = time.Time{}
	old := r.Version
	r.Owner, r.Boot, r.Epoch, r.Renewal = c.id, c.boot, r.Epoch+1, 1
	return c.commit(ctx, old, r, until)
}

// Renew extends local eligibility from the start of the successful operation.
// An acknowledgement received after the previous grant expired is too late.
func (c *Candidate) Renew(ctx context.Context) error {
	return c.change(ctx, func(r *Record, until *time.Time) error {
		r.Renewal++
		*until = time.Now().Add(c.lease)
		return nil
	})
}

// Apply commits a replacement snapshot built from the indicated version.
// The caller must reconcile an ambiguous commit before proposing a new one.
func (c *Candidate) Apply(ctx context.Context, base Version, snapshot []byte) error {
	return c.change(ctx, func(r *Record, _ *time.Time) error {
		if r.Version != base {
			return ErrFenced
		}
		if len(snapshot) > maxSnapshot {
			return errInvalid
		}
		r.Snapshot = bytes.Clone(snapshot)
		r.Revision++
		return nil
	})
}

// Release conditionally relinquishes ownership without deleting history.
func (c *Candidate) Release(ctx context.Context) error {
	return c.change(ctx, func(r *Record, _ *time.Time) error {
		r.Owner, r.Boot, r.Renewal = "", "", 0
		return nil
	})
}

func (c *Candidate) change(ctx context.Context, edit func(*Record, *time.Time) error) error {
	if !c.busy.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer c.busy.Store(false)
	g := c.active.Load()
	if g == nil || !time.Now().Before(g.until) {
		return ErrFenced
	}
	next, until := g.record, g.until
	if err := edit(&next, &until); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, g.until)
	defer cancel()
	return c.commit(ctx, g.record.Version, next, until)
}

func (c *Candidate) commit(ctx context.Context, old Version, next Record, until time.Time) error {
	if !next.valid(c.cluster) {
		c.active.Store(nil)
		return errInvalid
	}
	if err := ctx.Err(); err != nil {
		c.active.Store(nil)
		return err
	}
	ok, err := c.store.CompareAndSwap(ctx, old, next)
	if err != nil || !ok {
		c.active.Store(nil)
		if err != nil {
			return err
		}
		return ErrFenced
	}
	deadline, _ := ctx.Deadline()
	if err := ctx.Err(); err != nil {
		c.active.Store(nil)
		return err
	}
	if !time.Now().Before(deadline) {
		c.active.Store(nil)
		return context.DeadlineExceeded
	}
	if next.Owner == "" {
		c.active.Store(nil)
	} else {
		c.active.Store(&grant{next, until})
	}
	return nil
}

// Confirm performs a linearizable observation for a read-only response.
// It never extends the lease or authorizes an unconditional mutation.
func (c *Candidate) Confirm(ctx context.Context) error {
	if !c.busy.CompareAndSwap(false, true) {
		return ErrBusy
	}
	defer c.busy.Store(false)
	g := c.active.Load()
	if g == nil || !time.Now().Before(g.until) {
		return ErrFenced
	}
	ctx, cancel := context.WithDeadline(ctx, g.until)
	defer cancel()
	r, err := c.store.Read(ctx, c.cluster)
	deadline, _ := ctx.Deadline()
	if err != nil || ctx.Err() != nil || !time.Now().Before(deadline) || r.Version != g.record.Version || !bytes.Equal(r.Snapshot, g.record.Snapshot) {
		c.active.Store(nil)
		return ErrFenced
	}
	return nil
}
