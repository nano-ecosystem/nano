#!/usr/bin/env bash
# Generate short-lived identities in a private, new directory, never in the build context.
set -euo pipefail
umask 077
mkdir "${1:?give a new directory under the private test root}"
cd "$1"
openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -subj /CN=nano-kind -days 1 -addext 'basicConstraints=critical,CA:TRUE' \
  -keyout ca.key -out ca.crt
for role in seed domain edge; do
  openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=$role" -keyout "$role.key" -out "$role.csr"
  printf 'basicConstraints=CA:FALSE\nextendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:%s\n' "$role" > "$role.ext"
  openssl x509 -req -days 1 -CA ca.crt -CAkey ca.key -CAcreateserial \
    -in "$role.csr" -extfile "$role.ext" -out "$role.crt"
done
