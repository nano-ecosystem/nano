package seed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// modelStore implements only the atomic record contract. It is not a
// replacement for exercising native lease expiry and database failover.
type modelStore struct {
	mu      sync.Mutex
	records map[string]Record
	after   func() error
}

func (m *modelStore) Read(_ context.Context, cluster string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[cluster]
	r.Cluster = cluster
	r.Snapshot = bytes.Clone(r.Snapshot)
	return r, nil
}

func (m *modelStore) CompareAndSwap(_ context.Context, old Version, next Record) (bool, error) {
	m.mu.Lock()
	prev := m.records[old.Cluster]
	prev.Cluster = old.Cluster
	if prev.Version != old {
		m.mu.Unlock()
		return false, nil
	}
	if m.records == nil {
		m.records = make(map[string]Record)
	}
	next.Snapshot = bytes.Clone(next.Snapshot)
	m.records[old.Cluster] = next
	m.mu.Unlock()
	if m.after != nil {
		return true, m.after()
	}
	return true, nil
}

const lease = 6 * time.Second

func candidate(t *testing.T, store Store, ns, name string) *Candidate {
	t.Helper()
	c, err := New(store, ns, name, lease)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustLead(t *testing.T, c *Candidate) Record {
	t.Helper()
	if err := c.Campaign(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, ok := c.Current()
	if !ok {
		t.Fatal("no confirmed grant")
	}
	return r
}

func TestSimultaneousCampaign(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &modelStore{}
		for _, ns := range []string{"Arena", "arena", "arena/1"} {
			start := make(chan struct{})
			elected := make(chan *Candidate, 12)
			for i := range 12 {
				c := candidate(t, store, ns, fmt.Sprint(i))
				go func() {
					<-start
					if err := c.Campaign(t.Context()); err == nil {
						elected <- c
					} else if !errors.Is(err, ErrFenced) {
						t.Error(err)
					}
				}()
			}
			close(start)
			synctest.Wait()
			if len(elected) != 1 {
				t.Fatalf("namespace %q: %d winners", ns, len(elected))
			}
			r, ok := (<-elected).Current()
			if !ok || r.Cluster != ns || r.Epoch != 1 || r.Renewal != 1 || r.Revision != 0 || r.Boot == "" {
				t.Fatalf("invalid initial version: %+v", r.Version)
			}
		}
	})
}

func TestRenewalAndTakeover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store := &modelStore{}
		a, b := candidate(t, store, "c", "seed"), candidate(t, store, "c", "seed")
		initial := mustLead(t, a)
		if !errors.Is(b.Campaign(ctx), ErrFenced) {
			t.Fatal("premature takeover")
		}
		time.Sleep(lease / 2)
		if err := a.Renew(ctx); err != nil {
			t.Fatal(err)
		}
		fresh, ok := a.Current()
		if !ok || fresh.Renewal != initial.Renewal+1 {
			t.Fatal("renewal not confirmed")
		}
		time.Sleep(lease / 2)
		if !errors.Is(b.Campaign(ctx), ErrFenced) {
			t.Fatal("ignored renewal")
		}
		data := []byte("members")
		if err := a.Apply(ctx, fresh.Version, data); err != nil {
			t.Fatal(err)
		}
		data[0] = '!'
		applied, _ := a.Current()
		if applied.Revision != 1 || string(applied.Snapshot) != "members" {
			t.Fatalf("bad membership: %+v", applied)
		}
		applied.Snapshot[0] = '!'
		if !errors.Is(a.Apply(ctx, fresh.Version, nil), ErrFenced) {
			t.Fatal("accepted stale revision")
		}
		if current, ok := a.Current(); !ok || string(current.Snapshot) != "members" {
			t.Fatal("snapshot ownership lost")
		}
		time.Sleep(lease)
		if _, ok := a.Current(); ok {
			t.Fatal("membership write extended authority")
		}
		taken := mustLead(t, b)
		if taken.Epoch != 2 || taken.Boot == initial.Boot || taken.Revision != 1 || string(taken.Snapshot) != "members" {
			t.Fatalf("lost state or reused incarnation: %+v", taken)
		}
		for _, err := range []error{a.Renew(ctx), a.Apply(ctx, applied.Version, nil), a.Release(ctx)} {
			if !errors.Is(err, ErrFenced) {
				t.Fatalf("expired grant: %v", err)
			}
		}
		if err := b.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := b.Current(); ok {
			t.Fatal("released holder still active")
		}
		again := mustLead(t, a)
		if again.Epoch != 3 || again.Revision != 1 || string(again.Snapshot) != "members" {
			t.Fatal("release reset durable history")
		}
	})
}

func TestStoreFencesLiveLocalGrant(t *testing.T) {
	for _, op := range []string{"renew", "release", "apply"} {
		t.Run(op, func(t *testing.T) {
			store := &modelStore{}
			a, b := candidate(t, store, "c", "a"), candidate(t, store, "c", "b")
			r := mustLead(t, a)
			// Model expiry of a provider-side lease before the local timer fires.
			store.records["c"] = Record{Version: Version{Cluster: "c", Epoch: r.Epoch}}
			replacement := mustLead(t, b)
			var err error
			switch op {
			case "renew":
				err = a.Renew(t.Context())
			case "release":
				err = a.Release(t.Context())
			case "apply":
				err = a.Apply(t.Context(), r.Version, []byte("stale"))
			}
			found, _ := store.Read(t.Context(), "c")
			if !errors.Is(err, ErrFenced) || found.Version != replacement.Version || len(found.Snapshot) != 0 {
				t.Fatalf("stale %s: %v, %+v", op, err, found)
			}
			if _, ok := a.Current(); ok {
				t.Fatal("conflict did not demote")
			}
		})
	}
}

func TestAmbiguousCommitAndLateAcknowledgment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store := &modelStore{}
		c := candidate(t, store, "c", "a")
		r := mustLead(t, c)
		lost := errors.New("reply lost")
		store.after = func() error { return lost }
		if err := c.Apply(ctx, r.Version, []byte("once")); !errors.Is(err, lost) {
			t.Fatal(err)
		}
		if _, ok := c.Current(); ok {
			t.Fatal("ambiguous write retained authority")
		}
		if !errors.Is(c.Campaign(ctx), ErrFenced) {
			t.Fatal("reclaimed uncertain grant")
		}
		time.Sleep(lease)
		store.after = func() error { time.Sleep(lease); return nil }
		if err := c.Campaign(ctx); err == nil {
			t.Fatal("accepted delayed reply")
		}
		if _, ok := c.Current(); ok {
			t.Fatal("late reply restored authority")
		}
		got, _ := store.Read(ctx, "c")
		if got.Revision != 1 || got.Epoch != 2 || string(got.Snapshot) != "once" {
			t.Fatalf("lost or replayed commit: %+v", got)
		}
	})
}

func TestInvalidAuthority(t *testing.T) {
	for _, tc := range []struct {
		store  Store
		ns, id string
		ttl    time.Duration
	}{
		{nil, "c", "a", lease}, {&modelStore{}, "", "a", lease}, {&modelStore{}, "c", "", lease}, {&modelStore{}, "c", "a", 0},
	} {
		if _, err := New(tc.store, tc.ns, tc.id, tc.ttl); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	for _, v := range []Version{{Epoch: math.MaxInt64}, {Epoch: 1, Owner: "broken"}, {Revision: 1}} {
		store := &modelStore{records: map[string]Record{"c": {Version: v}}}
		if err := candidate(t, store, "c", "a").Campaign(t.Context()); err == nil || errors.Is(err, ErrFenced) {
			t.Fatalf("invalid version %+v: %v", v, err)
		}
	}
}

func TestDelayedRenewalDoesNotExtendLocalGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &modelStore{}
		c := candidate(t, store, "c", "a")
		r := mustLead(t, c)
		if err := c.Campaign(t.Context()); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		started, finish := make(chan struct{}), make(chan struct{})
		store.after = func() error { close(started); <-finish; return nil }
		time.Sleep(lease / 2)
		done := make(chan error, 1)
		go func() { done <- c.Renew(t.Context()) }()
		<-started
		if err := c.Apply(t.Context(), r.Version, nil); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		if err := c.Campaign(t.Context()); !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		time.Sleep(lease / 2)
		if _, ok := c.Current(); ok {
			t.Fatal("reported active while expired renewal was outstanding")
		}
		close(finish)
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if _, ok := c.Current(); ok {
			t.Fatal("late renewal restored authority")
		}
	})
}

func TestBoundedUpdates(t *testing.T) {
	ctx := t.Context()
	store := &modelStore{}
	c := candidate(t, store, "c", "a")
	r := mustLead(t, c)
	if err := c.Apply(ctx, r.Version, make([]byte, maxSnapshot+1)); !errors.Is(err, errInvalid) {
		t.Fatal(err)
	}
	if err := c.Apply(ctx, r.Version, make([]byte, maxSnapshot)); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.Renew(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, ok := c.Current(); ok {
		t.Fatal("canceled renewal was not fenced")
	}
	got, _ := store.Read(ctx, "c")
	if got.Renewal != 1 || got.Revision != 1 || len(got.Snapshot) != maxSnapshot {
		t.Fatal("canceled renewal reached the store")
	}
	store.records["c"] = Record{Version: Version{Cluster: "c", Epoch: 1, Revision: math.MaxInt64}}
	r = mustLead(t, c)
	if err := c.Apply(ctx, r.Version, nil); !errors.Is(err, errInvalid) {
		t.Fatal(err)
	}
	if _, ok := c.Current(); ok {
		t.Fatal("counter overflow retained authority")
	}
}

type interruptedRead struct {
	Store
	fail bool
}

func (s *interruptedRead) Read(ctx context.Context, ns string) (Record, error) {
	if s.fail {
		return Record{}, context.DeadlineExceeded
	}
	return s.Store.Read(ctx, ns)
}

func TestInterruptedObservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &interruptedRead{Store: &modelStore{}}
		mustLead(t, candidate(t, store, "c", "a"))
		b := candidate(t, store, "c", "b")
		if err := b.Campaign(t.Context()); !errors.Is(err, ErrFenced) {
			t.Fatal(err)
		}
		time.Sleep(lease)
		store.fail = true
		if err := b.Campaign(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		store.fail = false
		if err := b.Campaign(t.Context()); !errors.Is(err, ErrFenced) {
			t.Fatal("reused observation from before read failure")
		}
		time.Sleep(lease)
		if r := mustLead(t, b); r.Epoch != 2 {
			t.Fatal(r.Version)
		}
	})
}

func TestCancellationDuringCommit(t *testing.T) {
	store := &modelStore{}
	c := candidate(t, store, "c", "a")
	mustLead(t, c)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.after = func() error { cancel(); return nil }
	if err := c.Renew(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	if _, ok := c.Current(); ok {
		t.Fatal("canceled commit retained authority")
	}
}

// pendingDeadline models the interval between crossing a deadline and the
// timer goroutine delivering cancellation. A storage reply may arrive in
// this interval, while the parent context still reports no error.
type pendingDeadline struct {
	context.Context
	at time.Time
}

func (p pendingDeadline) Deadline() (time.Time, bool) { return p.at, true }

func TestReplyBeforeCancellationDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &modelStore{}
		c := candidate(t, store, "c", "a")
		initial := mustLead(t, c)
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx := pendingDeadline{parent, time.Now().Add(lease / 2)}
		store.after = func() error {
			time.Sleep(time.Until(ctx.at))
			return nil
		}
		err := c.Apply(ctx, initial.Version, []byte("joined"))
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("expected deadline rejection before cancellation, got %v (parent: %v)", err, ctx.Err())
		}
		if _, ok := c.Current(); ok {
			t.Fatal("late acknowledgement retained local authority")
		}
		if err := c.Renew(t.Context()); !errors.Is(err, ErrFenced) {
			t.Fatalf("renewed uncertain grant: %v", err)
		}
		got, _ := store.Read(t.Context(), "c")
		if got.Revision != 1 || string(got.Snapshot) != "joined" || got.Renewal != initial.Renewal {
			t.Fatalf("committed update lost or repeated: %+v", got)
		}
	})
}

type pausedWrite struct {
	Store
	started, resume chan struct{}
}

func (s *pausedWrite) CompareAndSwap(ctx context.Context, old Version, next Record) (bool, error) {
	if next.Revision != old.Revision {
		close(s.started)
		<-s.resume
	}
	return s.Store.CompareAndSwap(ctx, old, next)
}

func TestInFlightMembershipWriteAcrossTakeover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &modelStore{}
		paused := &pausedWrite{store, make(chan struct{}), make(chan struct{})}
		resume := sync.OnceFunc(func() { close(paused.resume) })
		defer resume()
		a := candidate(t, paused, "c", "a")
		b := candidate(t, store, "c", "b")
		first := mustLead(t, a)
		ctx := t.Context()
		if err := b.Campaign(ctx); !errors.Is(err, ErrFenced) {
			t.Fatalf("standby did not observe active grant: %v", err)
		}
		result := make(chan error, 1)
		go func() { result <- a.Apply(ctx, first.Version, []byte("stale")) }()
		<-paused.started
		time.Sleep(lease)
		second := mustLead(t, b)
		if err := b.Apply(ctx, second.Version, []byte("fresh")); err != nil {
			t.Fatal(err)
		}
		// The provider still attempts the old operation despite cancellation.
		// Only the version check at the store can protect the new membership.
		resume()
		if err := <-result; !errors.Is(err, ErrFenced) {
			t.Fatalf("old write not fenced by provider: %v", err)
		}
		got, _ := store.Read(ctx, "c")
		current, ok := b.Current()
		if !ok || got.Version != current.Version || got.Epoch != first.Epoch+1 ||
			got.Revision != 1 || string(got.Snapshot) != "fresh" {
			t.Fatalf("takeover lost committed membership: %+v", got)
		}
	})
}

func TestConfirmNeverExtendsAuthority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store := &modelStore{}
		c := candidate(t, store, "c", "a")
		if err := c.Confirm(ctx); !errors.Is(err, ErrFenced) {
			t.Fatal(err)
		}
		mustLead(t, c)
		time.Sleep(lease / 2)
		if err := c.Confirm(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(lease / 2)
		if err := c.Confirm(ctx); !errors.Is(err, ErrFenced) {
			t.Fatal("confirmation extended a lease")
		}
		d := candidate(t, store, "d", "a")
		mustLead(t, d)
		store.records["d"] = Record{Version: Version{Cluster: "d", Epoch: 2}}
		if !errors.Is(d.Confirm(ctx), ErrFenced) {
			t.Fatal("served read from superseded owner")
		}
		if _, ok := d.Current(); ok {
			t.Fatal("retained superseded grant")
		}
	})
}
