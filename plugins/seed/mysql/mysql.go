// Package mysql provides a Seed store for MySQL with InnoDB.
package mysql

import (
	"database/sql"
	"errors"

	"github.com/go-sql-driver/mysql"
	"github.com/nano-ecosystem/nano/cluster"
	"github.com/nano-ecosystem/nano/plugins/seed/internal/sqlstore"
)

// Schema uses binary keys and tokens to avoid collation and padding aliases.
const Schema = `CREATE TABLE IF NOT EXISTS nano_seed_v1 (
 ns VARBINARY(255) PRIMARY KEY,
 token BLOB NOT NULL,
 body MEDIUMBLOB NOT NULL
) ENGINE=InnoDB`

// New uses a writer-only go-sql-driver/mysql pool. Run Schema separately.
func New(db *sql.DB) (cluster.SeedStore, error) {
	return sqlstore.New(db, func(err error) bool {
		var conflict *mysql.MySQLError
		return errors.As(err, &conflict) && conflict.Number == 1062
	})
}
