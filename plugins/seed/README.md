# Optional Nano Seed stores

This Go module is separate from Nano Core. Only dedicated HA Seeds need it.
A single Seed still needs **no database**. Do not use these packages for
`cluster.Discovery`, game state or automatic failover between databases.

## Choose one authority

| Import | Constructor | Requirements |
| --- | --- | --- |
| `github.com/nano-ecosystem/nano/plugins/seed/etcd` | `etcd.New(client)` | An application-owned `*clientv3.Client`, v3 transactions and leases |
| `github.com/nano-ecosystem/nano/plugins/seed/postgres` | `postgres.New(db)` | A writer-only `*sql.DB`; tested with `github.com/lib/pq` |
| `github.com/nano-ecosystem/nano/plugins/seed/mysql` | `mysql.New(db)` | InnoDB, `github.com/go-sql-driver/mysql` |
| `github.com/nano-ecosystem/nano/plugins/seed/tidb` | `tidb.New(db)` | A TiDB SQL endpoint using `github.com/go-sql-driver/mysql`, strong reads |

Each constructor returns `(cluster.SeedStore, error)`. It checks the client
argument, not connectivity. Close the client or pool **after** stopping the
Seed. In a checkout use a temporary Go workspace containing the repository
root and this module. Do not copy a local replace directive into a release.

For SQL, apply the selected package's `Schema` string once with a migration
account in a new, dedicated schema. Inspect any existing table first;
`IF NOT EXISTS` does not check compatibility. Grant the Seed account only
SELECT, INSERT and UPDATE on `nano_seed_v1`. Here is a TiDB option builder
after schema installation, with an already authenticated writer pool:

```go
func authority(db *sql.DB, id string, seeds map[string]string) (nano.Option, error) {
    store, err := tidb.New(db)
    if err != nil {
        return nil, err
    }
    return nano.WithSeedHA(cluster.SeedHA{
        ClusterID: "arena", NodeID: id, Seeds: seeds, Store: store,
    }), nil
}
```

Configure `nano.WithSeed()` and `nano.WithClusterMTLS` separately.
[Cluster guide](../../docs/clustering.md) · [Failure model](../../docs/dev/v0.13-design.md).
Never give the database credentials to an Edge or Domain. Use verified
TLS to storage; cluster mTLS does **not** configure the storage connection.

## Consistency and maintenance

* Use one durable writer or one consensus group for all Seeds. Each cluster
  ID selects an exact namespace, not a prefix. Separation of keys is not
  access control: use independent credentials and schemas or dedicated
  stores across trust boundaries.
* SQL uses a binary primary key and compares a binary version token in the
  same autocommit write as the complete snapshot. There is no timestamp or
  advisory lock. Disable stale reads, read splitting and TiDB low-resolution
  timestamps. Never promote a replica that can lose acknowledged writes.
  A unique-key conflict is a lost campaign, not permission to overwrite.
* etcd reads two keys in a single linearizable transaction. Grant access to
  `/nano/seed/v1/<base64url-without-padding-of-cluster-ID>/` and the lease
  operations. The durable record survives expiry. Only the owner key gets
  a native six-second lease. The committing transaction compares both
  modification revisions. Membership changes do not renew ownership.
* All providers assume trusted writers and honor caller cancellation.
  A timeout is not proof of rollback. Do not automatically replay the write
  or substitute an empty store. Retain the record on shutdown, including
  the epoch and membership revision. Never rewind a live namespace.
  Use a new isolated cluster and drain ingress to change stores.

## Reproduce

In this directory run `go vet ./...` and `go test -race -count=1 ./...` for
offline checks. From the repository root, run
`bash .github/coverage/seed.sh` on a disposable Linux host with Docker,
Go 1.26 and OpenSSL. Use a fresh checkout with ports 25001–25004 free.
The script starts four pinned images in sequence on loopback, checks real
writes and removes only its own containers. It writes nine profiles (including four CLI runs) to
`profiles/`. It uses TiDB's single-process test engine, not a multi-region
cluster. It tests neither database replication nor disk-loss recovery.
