// Package etcd provides a Seed store using etcd v3 transactions and native leases.
package etcd

import (
	"context"
	"encoding/base64"
	"errors"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/internal/record"
	v3 "go.etcd.io/etcd/client/v3"
)

type store struct{ client *v3.Client }

// New uses an application-owned client with access to /nano/seed/v1/.
// The persisted snapshot is never attached to the expiring ownership lease.
func New(client *v3.Client) (cluster.SeedStore, error) {
	if client == nil {
		return nil, errors.New("seed store: missing etcd client")
	}
	return &store{client}, nil
}

type state struct {
	value                   cluster.SeedRecord
	key, owner              string
	revision, leaseRevision int64
}

// A single linearizable transaction observes both keys at the same revision.
func (s *store) load(ctx context.Context, ns string) (state, error) {
	if !record.ValidID(ns) {
		return state{}, record.ErrInvalid
	}
	prefix := "/nano/seed/v1/" + base64.RawURLEncoding.EncodeToString([]byte(ns))
	v := state{key: prefix + "/record", owner: prefix + "/owner"}
	tx, err := s.client.Txn(ctx).Then(v3.OpGet(v.key), v3.OpGet(v.owner)).Commit()
	if err != nil {
		return state{}, err
	}
	data, active := tx.Responses[0].GetResponseRange().Kvs, tx.Responses[1].GetResponseRange().Kvs
	v.value.Cluster = ns
	if len(data) > 0 {
		if data[0].Lease != 0 {
			return state{}, record.ErrInvalid
		}
		v.value, err = record.Decode(ns, data[0].Value)
		if err != nil {
			return state{}, err
		}
		v.revision = data[0].ModRevision
	}
	if len(active) == 0 {
		v.value.Owner, v.value.Boot, v.value.Renewal = "", "", 0
	} else {
		if v.value.Owner == "" || active[0].Lease == 0 || string(active[0].Value) != v.value.Boot {
			return state{}, record.ErrInvalid
		}
		v.leaseRevision = active[0].ModRevision
	}
	return v, nil
}

func (s *store) Read(ctx context.Context, ns string) (cluster.SeedRecord, error) {
	v, err := s.load(ctx, ns)
	return v.value, err
}

func (s *store) CompareAndSwap(ctx context.Context, old cluster.SeedVersion, next cluster.SeedRecord) (bool, error) {
	if !record.Transition(old, next.Version) {
		return false, record.ErrInvalid
	}
	data, err := record.Encode(next)
	if err != nil {
		return false, err
	}
	v, err := s.load(ctx, old.Cluster)
	if err != nil || v.value.Version != old {
		return false, err
	}
	ops := []v3.Op{v3.OpPut(v.key, string(data))}
	switch {
	case next.Owner == "":
		ops = append(ops, v3.OpDelete(v.owner))
	case next.Epoch != old.Epoch || next.Renewal != old.Renewal:
		if next.Epoch != old.Epoch && v.leaseRevision != 0 {
			return false, nil
		}
		// Match the 6-second Nano lease. Only the conditional transaction
		// can install a new lease. Never revoke on an ambiguous outcome:
		// a committed transaction may already depend on it. Unused leases expire.
		lease, err := s.client.Grant(ctx, 6)
		if err != nil {
			return false, err
		}
		ops = append(ops, v3.OpPut(v.owner, next.Boot, v3.WithLease(lease.ID)))
	}
	tx, err := s.client.Txn(ctx).If(
		v3.Compare(v3.ModRevision(v.key), "=", v.revision),
		v3.Compare(v3.ModRevision(v.owner), "=", v.leaseRevision),
	).Then(ops...).Commit()
	if err != nil {
		return false, err
	}
	return tx.Succeeded, nil
}
