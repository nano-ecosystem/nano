#!/usr/bin/env bash
# Install only into a new disposable directory, never a global bin directory.
set -euo pipefail
[[ $(uname -sm) == "Linux x86_64" ]]
dest=${1:?pass a new tools directory}
mkdir "$dest"
cd "$dest"
download() {
  curl --fail --silent --show-error --location --retry 3 --max-time 120 -o "$1" "$2"
  echo "$3  $1" | sha256sum -c -
}
download kind https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64 \
  aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
download kubectl https://dl.k8s.io/release/v1.35.8/bin/linux/amd64/kubectl \
  874d5e72dbb819f43cff16bcd1e4f8bac5b7f2361fe1e55049b0a6c676fb0cbf
download helm.tgz https://get.helm.sh/helm-v3.22.2-linux-amd64.tar.gz \
  ceb5ab7ba9f8e973a79c23fe68b5932dbf4f943cb2de0679aaf54e68794a9ffd
tar -xzf helm.tgz --strip-components=1 linux-amd64/helm
chmod 755 kind helm kubectl
