// Package tidb provides a Seed store for TiDB using non-stale transactional reads.
package tidb

import (
	"database/sql"

	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/mysql"
)

// Schema is the byte-exact table migration accepted by TiDB.
const Schema = mysql.Schema

// New uses a go-sql-driver/mysql pool connected to TiDB. Do not enable
// stale reads or low-resolution timestamps on this pool. Run Schema separately.
func New(db *sql.DB) (cluster.SeedStore, error) { return mysql.New(db) }
