package cluster

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	pb "github.com/nano-ecosystem/nano/cluster/clusterpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type controlDB struct {
	mu   sync.Mutex
	row  SeedRecord
	down bool
}

func (d *controlDB) Read(_ context.Context, id string) (SeedRecord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return SeedRecord{}, errors.New("private driver diagnostics")
	}
	r := d.row
	r.Cluster = id
	r.Snapshot = bytes.Clone(r.Snapshot)
	return r, nil
}
func (d *controlDB) CompareAndSwap(_ context.Context, prev SeedVersion, next SeedRecord) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return false, errors.New("private driver diagnostics")
	}
	r := d.row
	r.Cluster = prev.Cluster
	if r.Version != prev {
		return false, nil
	}
	next.Snapshot = bytes.Clone(next.Snapshot)
	d.row = next
	return true, nil
}
func (d *controlDB) outage(down bool) { d.mu.Lock(); d.down = down; d.mu.Unlock() }

func controlMember() *pb.Incarnation {
	return &pb.Incarnation{NodeId: "room", BootId: "boot-1", Info: &pb.MemberInfo{ServiceAddr: "127.0.0.1:23555", Services: []string{"Room"}}}
}

func TestControlElectionAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &controlDB{}
		ctx := t.Context()
		start := func(id string) *seedControl {
			h := newSeedControl(SeedHA{ClusterID: "arena", NodeID: id, Store: db})
			h.start()
			t.Cleanup(h.stop)
			synctest.Wait()
			return h
		}
		a, b := start("a"), start("b")
		observe := &pb.MembershipRequest{Cluster: "arena"}
		call := func(c *seedControl, q *pb.MembershipRequest) *pb.MembershipView {
			t.Helper()
			v, err := c.Reconcile(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		first := call(a, observe)
		if !first.Active || first.Epoch != 1 || call(b, observe).Active {
			t.Fatal("not one active Seed")
		}
		q := &pb.MembershipRequest{Cluster: "arena", Epoch: 1, Member: controlMember()}
		joined := call(a, q)
		if joined.Revision != 1 || len(joined.Members) != 1 || !proto.Equal(call(a, q), joined) {
			t.Fatal("registration replay changed membership")
		}
		for _, change := range []func(*pb.MembershipRequest){
			func(q *pb.MembershipRequest) { q.Member.BootId = "new" },
			func(q *pb.MembershipRequest) { q.Member.NodeId = "other" },
			func(q *pb.MembershipRequest) { q.Member.Info.ServiceAddr = "127.0.0.1:25678" },
			func(q *pb.MembershipRequest) { q.Member.Info.Services = nil },
			func(q *pb.MembershipRequest) { q.Member.BootId = "new"; q.Leave = true },
		} {
			wrong := proto.Clone(q).(*pb.MembershipRequest)
			change(wrong)
			if _, err := a.Reconcile(ctx, wrong); status.Code(err) != codes.AlreadyExists {
				t.Fatalf("identity conflict: %v", err)
			}
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if !proto.Equal(call(a, q), joined) {
			t.Fatal("renewal replaced membership")
		}
		a.stop()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		fresh := call(b, observe)
		if !fresh.Active || fresh.Epoch != 2 || fresh.Revision != 1 || len(fresh.Members) != 1 {
			t.Fatalf("missing takeover snapshot: %v", fresh)
		}
		if _, err := b.Reconcile(ctx, q); status.Code(err) != codes.Aborted {
			t.Fatalf("old epoch: %v", err)
		}
		q.Epoch = 2
		call(b, q)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		empty := call(b, observe)
		if empty.Revision != 2 || len(empty.Members) != 0 {
			t.Fatalf("expired member retained: %v", empty)
		}
		if _, err := b.Reconcile(ctx, q); status.Code(err) != codes.Aborted {
			t.Fatalf("delayed join revived an expired member: %v", err)
		}
		q.Revision = 2
		q.Member.BootId = "boot-2"
		if call(b, q).Revision != 3 {
			t.Fatal("unable to admit replacement")
		}
		q.Leave = true
		removed := call(b, q)
		if removed.Revision != 4 || !proto.Equal(removed, call(b, q)) {
			t.Fatal("leave not idempotent")
		}
	})
}

func TestControlQuorumLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &controlDB{}
		a := newSeedControl(SeedHA{ClusterID: "arena", NodeID: "a", Store: db})
		a.start()
		defer a.stop()
		synctest.Wait()
		q := &pb.MembershipRequest{Cluster: "arena", Epoch: 1, Member: controlMember()}
		ctx := t.Context()
		for _, bad := range []*pb.MembershipRequest{nil, {Cluster: "other"}, {Cluster: "arena", Leave: true}, {Cluster: "arena", Member: &pb.Incarnation{}}} {
			if _, err := a.Reconcile(ctx, bad); err == nil {
				t.Fatal("accepted invalid request")
			}
		}
		db.outage(true)
		if _, err := a.Reconcile(ctx, q); status.Code(err) != codes.Unavailable || status.Convert(err).Message() == "private driver diagnostics" {
			t.Fatal(err)
		}
		time.Sleep(8 * time.Second)
		synctest.Wait()
		db.outage(false)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		got, err := a.Reconcile(ctx, &pb.MembershipRequest{Cluster: "arena"})
		if err != nil || !got.Active || got.Epoch != 2 || got.Revision != 0 {
			t.Fatalf("unsafe recovery: %v %v", got, err)
		}
		a.stop()
		if _, err := a.Reconcile(ctx, q); status.Code(err) != codes.Unavailable {
			t.Fatal(err)
		}
	})
}

func TestControlRejectsCorruptSnapshots(t *testing.T) {
	h := newSeedControl(SeedHA{ClusterID: "arena", NodeID: "a", Store: &controlDB{}})
	defer h.cancel()
	r := SeedRecord{Version: SeedVersion{Cluster: "arena", Epoch: 2, Revision: 1}}
	for _, v := range []*pb.MembershipView{
		nil, {Cluster: "other", Epoch: 1, Revision: 1}, {Cluster: "arena", Revision: 1, Epoch: 3},
		{Cluster: "arena", Revision: 1, Epoch: 1, Members: []*pb.Incarnation{controlMember(), controlMember()}},
	} {
		if v != nil {
			r.Snapshot, _ = proto.Marshal(v)
		}
		if _, err := h.decode(r); err == nil {
			t.Fatal("accepted inconsistent state")
		}
	}
}
