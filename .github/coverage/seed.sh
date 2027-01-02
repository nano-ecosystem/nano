#!/usr/bin/env bash
# Run only on an isolated development machine or a disposable CI runner.
set -euo pipefail
root="$(pwd)"
work=$(mktemp -d)
cid=
cleanup() {
  if [[ -n "$cid" ]]; then docker rm -f -v "$cid" >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
mkdir -p profiles
unset NANO_TEST_STORE NANO_TEST_BACKEND
(cd "$work" && GOWORK=off go work init "$root" "$root/plugins/seed")
export GOWORK="$work/go.work"
cd plugins/seed
out="$root/profiles"
go vet ./...
go test -race -count=1 -covermode=atomic -coverpkg=./... -coverprofile="$out/seed-unit.out" ./...

# Keep credentials disposable. No host mounts and no user-supplied targets.
password=$(openssl rand -hex 18)
run_store() {
  local engine=$1 port=$2 dsn=$3
  shift 3
  cid=$(docker run -d -p "127.0.0.1:$port" "$@")
  NANO_TEST_BACKEND="$engine" NANO_TEST_STORE="$dsn" go test -v -race -count=1 -timeout=2m \
    -run '^TestProvider$' -covermode=atomic -coverpkg=./... \
    -coverprofile="$out/seed-$engine.out" . | tee "$work/$engine.log"
  grep -q '^--- PASS: TestProvider ' "$work/$engine.log"
  (
    cd "$root"
    GOWORK=off NANO_TEST_BACKEND="$engine" NANO_TEST_STORE="$dsn" go test \
      -v -race -count=1 -timeout=3m -run '^TestDevSeedStore$' -covermode=atomic \
      -coverprofile="$out/seed-$engine-cli.out" ./internal/cli | tee "$work/$engine-cli.log"
    grep -q '^--- PASS: TestDevSeedStore ' "$work/$engine-cli.log"
  )
  docker rm -f -v "$cid" >/dev/null
  cid=
}

run_store postgres 25001:5432 "host=127.0.0.1 port=25001 user=postgres password=$password dbname=postgres sslmode=disable connect_timeout=2" \
  -e POSTGRES_PASSWORD="$password" \
  postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93

run_store mysql 25002:3306 "probe:$password@tcp(127.0.0.1:25002)/probe?timeout=2s" \
  -e MYSQL_DATABASE=probe -e MYSQL_USER=probe -e MYSQL_PASSWORD="$password" -e MYSQL_RANDOM_ROOT_PASSWORD=yes \
  mysql:8.4@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea

run_store tidb 25003:4000 'root@tcp(127.0.0.1:25003)/test?timeout=2s' \
  pingcap/tidb:v8.5.5@sha256:f2178ff6cd26f190c64a92cf867148ec6ee6fa31e214cc402bfbbb6bf5f70f26 \
  --store=unistore --host=0.0.0.0 --advertise-address=127.0.0.1

run_store etcd 25004:2379 http://127.0.0.1:25004 \
  --entrypoint /usr/local/bin/etcd \
  gcr.io/etcd-development/etcd:v3.7.5@sha256:330f243d2836a7d6af3d0468c64d308b7db17cc932e0836fabb0f2e28518c58b \
  --data-dir=/tmp/seed --listen-client-urls=http://0.0.0.0:2379 --advertise-client-urls=http://127.0.0.1:2379
