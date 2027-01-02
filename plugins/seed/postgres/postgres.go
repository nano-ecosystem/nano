// Package postgres provides a Seed store for PostgreSQL.
package postgres

import (
	"database/sql"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/internal/sqlstore"
)

// Schema is the migration for a dedicated schema on a durable writer.
const Schema = `CREATE TABLE IF NOT EXISTS nano_seed_v1 (
 ns BYTEA PRIMARY KEY,
 token BYTEA NOT NULL,
 body BYTEA NOT NULL
)`

// New uses an application-owned writer pool. Run Schema separately.
func New(db *sql.DB) (cluster.SeedStore, error) { return sqlstore.New(db, nil) }
