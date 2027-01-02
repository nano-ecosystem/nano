// Package sqlstore implements a single-row fenced write on an authoritative SQL writer.
package sqlstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/internal/record"
)

type store struct {
	db                   *sql.DB
	read, create, update string
	duplicate            func(error) bool
}

// New uses PostgreSQL's explicit ON CONFLICT or MySQL's duplicate-key code.
// Never use an upsert that can overwrite a concurrent election winner.
func New(db *sql.DB, duplicate func(error) bool) (cluster.SeedStore, error) {
	if db == nil {
		return nil, errors.New("seed store: missing writer database")
	}
	s := &store{db: db, duplicate: duplicate}
	if duplicate == nil {
		s.read = "SELECT token, body FROM nano_seed_v1 WHERE ns=$1"
		s.create = "INSERT INTO nano_seed_v1 (ns,token,body) VALUES ($1,$2,$3) ON CONFLICT (ns) DO NOTHING"
		s.update = "UPDATE nano_seed_v1 SET token=$1, body=$2 WHERE ns=$3 AND token=$4"
	} else {
		s.read = "SELECT token, body FROM nano_seed_v1 WHERE ns=?"
		s.create = "INSERT INTO nano_seed_v1 (ns,token,body) VALUES (?,?,?)"
		s.update = "UPDATE nano_seed_v1 SET token=?, body=? WHERE ns=? AND token=?"
	}
	return s, nil
}

func (s *store) Read(ctx context.Context, ns string) (cluster.SeedRecord, error) {
	if !record.ValidID(ns) {
		return cluster.SeedRecord{}, record.ErrInvalid
	}
	var token, data []byte
	err := s.db.QueryRowContext(ctx, s.read, []byte(ns)).Scan(&token, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return cluster.SeedRecord{Version: cluster.SeedVersion{Cluster: ns}}, nil
	}
	if err != nil {
		return cluster.SeedRecord{}, err
	}
	r, err := record.Decode(ns, data)
	if err != nil {
		return cluster.SeedRecord{}, err
	}
	encoded, err := json.Marshal(r.Version)
	if err != nil || !bytes.Equal(encoded, token) {
		return cluster.SeedRecord{}, record.ErrInvalid
	}
	return r, nil
}

func (s *store) CompareAndSwap(ctx context.Context, old cluster.SeedVersion, next cluster.SeedRecord) (bool, error) {
	if !record.Transition(old, next.Version) {
		return false, record.ErrInvalid
	}
	data, err := record.Encode(next)
	if err != nil {
		return false, err
	}
	token, err := json.Marshal(next.Version)
	if err != nil {
		return false, err
	}
	var res sql.Result
	if old.Epoch == 0 {
		res, err = s.db.ExecContext(ctx, s.create, []byte(old.Cluster), token, data)
		if err != nil && s.duplicate != nil && s.duplicate(err) {
			return false, nil
		}
	} else {
		prior, e := json.Marshal(old)
		if e != nil {
			return false, e
		}
		res, err = s.db.ExecContext(ctx, s.update, token, data, []byte(old.Cluster), prior)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 0 && n != 1 {
		return false, errors.New("seed store: unexpected affected row count")
	}
	return n == 1, nil
}
