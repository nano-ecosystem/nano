package seed_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/etcd"
	"github.com/nano-ecosystem/nano/plugins/seed/mysql"
	"github.com/nano-ecosystem/nano/plugins/seed/postgres"
	"github.com/nano-ecosystem/nano/plugins/seed/tidb"
	v3 "go.etcd.io/etcd/client/v3"
)

func TestMissingClient(t *testing.T) {
	for _, newStore := range []func(*sql.DB) (cluster.SeedStore, error){mysql.New, postgres.New, tidb.New} {
		if _, err := newStore(nil); err == nil {
			t.Fatal("accepted nil database")
		}
	}
	if _, err := etcd.New(nil); err == nil {
		t.Fatal("accepted nil etcd client")
	}
}

func testStore(t *testing.T, backend, dsn string) (cluster.SeedStore, func(string, []byte)) {
	t.Helper()
	if backend == "etcd" {
		c, err := v3.New(v3.Config{Endpoints: []string{dsn}, DialTimeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		s, err := etcd.New(c)
		if err != nil {
			t.Fatal(err)
		}
		return s, func(ns string, raw []byte) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second*3)
			defer cancel()
			key := "/nano/seed/v1/" + base64.RawURLEncoding.EncodeToString([]byte(ns)) + "/record"
			if _, err := c.Put(ctx, key, string(raw)); err != nil {
				t.Fatal(err)
			}
		}
	}
	driver, schema, newStore := "mysql", mysql.Schema, mysql.New
	switch backend {
	case "postgres":
		driver, schema, newStore = "postgres", postgres.Schema, postgres.New
	case "tidb":
		schema, newStore = tidb.Schema, tidb.New
	case "mysql":
	default:
		t.Fatal("unknown backend")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for db.PingContext(ctx) != nil {
		if ctx.Err() != nil {
			t.Fatal("test database not ready")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		t.Fatal(err)
	}
	s, err := newStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return s, func(ns string, raw []byte) {
		query := "INSERT INTO nano_seed_v1 (ns,token,body) VALUES (?,?,?)"
		if driver == "postgres" {
			query = "INSERT INTO nano_seed_v1 (ns,token,body) VALUES ($1,$2,$3)"
		}
		if _, err := db.ExecContext(t.Context(), query, []byte(ns), []byte("wrong token"), raw); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProvider runs only against disposable instances. Use a new namespace for every run.
func TestProvider(t *testing.T) {
	backend, dsn := os.Getenv("NANO_TEST_BACKEND"), os.Getenv("NANO_TEST_STORE")
	if backend == "" && dsn == "" {
		t.Skip("run the disposable store suite")
	}
	if backend == "" || dsn == "" {
		t.Fatal("missing test store settings")
	}
	s, corrupt := testStore(t, backend, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	read := func(ns string) cluster.SeedRecord {
		t.Helper()
		r, err := s.Read(ctx, ns)
		if err != nil || r.Cluster != ns {
			t.Fatalf("read: %v", err)
		}
		return r
	}
	cas := func(want bool, prev cluster.SeedVersion, r cluster.SeedRecord) {
		t.Helper()
		ok, err := s.CompareAndSwap(ctx, prev, r)
		if err != nil || ok != want {
			t.Fatalf("CAS=%t want=%t: %v", ok, want, err)
		}
	}
	prefix := fmt.Sprintf("nano-test-%d/", time.Now().UnixNano())
	if _, err := s.Read(ctx, ""); err == nil {
		t.Fatal("accepted empty namespace")
	}
	bad := prefix + "bad"
	corrupt(bad, []byte("broken"))
	if _, err := s.Read(ctx, bad); err == nil {
		t.Fatal("accepted unreadable state")
	}
	if backend != "etcd" {
		bad = prefix + "mismatch"
		body, err := json.Marshal(cluster.SeedRecord{Version: cluster.SeedVersion{Cluster: bad, Epoch: 1}})
		if err != nil {
			t.Fatal(err)
		}
		corrupt(bad, body)
		if _, err := s.Read(ctx, bad); err == nil {
			t.Fatal("accepted inconsistent version")
		}
	}
	for _, suffix := range []string{"A", "a", "A ", "A/b"} {
		ns := prefix + suffix
		initial := read(ns)
		if initial.Version != (cluster.SeedVersion{Cluster: ns}) || len(initial.Snapshot) > 0 {
			t.Fatal("namespace collision")
		}
		const peers = 8
		var wg sync.WaitGroup
		winners := make(chan cluster.SeedRecord, peers)
		for i := range peers {
			wg.Go(func() {
				next := initial
				next.Epoch, next.Renewal, next.Owner, next.Boot = 1, 1, "node", fmt.Sprint(i)
				ok, err := s.CompareAndSwap(ctx, initial.Version, next)
				if err != nil {
					t.Error(err)
				} else if ok {
					winners <- next
				}
			})
		}
		wg.Wait()
		if len(winners) != 1 {
			t.Fatalf("election winners: %d", len(winners))
		}
		win := <-winners
		if read(ns).Version != win.Version {
			t.Fatal("wrong owner")
		}
		broken := win
		broken.Revision++
		broken.Snapshot = make([]byte, 512<<10+1)
		if ok, err := s.CompareAndSwap(ctx, win.Version, broken); ok || err == nil {
			t.Fatal("oversized write")
		}
		renew := win
		renew.Renewal++
		cas(true, win.Version, renew)
		stale := win
		stale.Revision++
		cas(false, win.Version, stale)
		active := renew
		active.Revision++
		active.Snapshot = []byte{0, 0xff, 11}
		cas(true, renew.Version, active)
		released := active
		released.Owner, released.Boot, released.Renewal = "", "", 0
		wrong := active.Version
		wrong.Cluster += "x"
		if ok, err := s.CompareAndSwap(ctx, wrong, released); ok || err == nil {
			t.Fatal("cross-cluster write")
		}
		got := read(ns)
		got.Snapshot[0] = 7
		if !bytes.Equal(read(ns).Snapshot, active.Snapshot) {
			t.Fatal("aliased snapshot")
		}
		stop, done := context.WithCancel(ctx)
		done()
		if _, err := s.Read(stop, ns); err == nil {
			t.Fatal("cancellation read as absence")
		}
		if ok, err := s.CompareAndSwap(stop, active.Version, released); ok || err == nil {
			t.Fatal("ignored cancellation")
		}
		if backend == "etcd" && suffix == "A" {
			other := active
			other.Epoch++
			other.Boot = "other"
			other.Renewal = 1
			cas(false, active.Version, other)
			until := time.Now().Add(12 * time.Second)
			for read(ns).Owner != "" && time.Now().Before(until) {
				time.Sleep(200 * time.Millisecond)
			}
			cas(false, active.Version, released)
		} else {
			cas(true, active.Version, released)
		}
		after := read(ns)
		if after.Version != released.Version || !bytes.Equal(after.Snapshot, active.Snapshot) {
			t.Fatal("lost state on release")
		}
		next := active
		next.Epoch++
		next.Renewal = 1
		next.Owner = "second"
		cas(true, after.Version, next)
		cas(false, active.Version, released)
		if read(ns).Version != next.Version {
			t.Fatal("stale write")
		}
	}
}
