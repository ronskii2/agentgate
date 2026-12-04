#!/usr/bin/env bash
# Run a command inside a fresh network namespace that only has a loopback
# interface, so any hidden network access fails (SPEC §8.2.1). Go module downloads
# are disabled as well (GOPROXY=off, GOFLAGS=-mod=readonly).
#
# Usage: scripts/offline.sh <command> [args...]
set -euo pipefail

export GOPROXY=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local
inner='ip link set lo up 2>/dev/null || true; exec "$@"'

if unshare -rn true 2>/dev/null; then
  exec unshare -rn bash -c "$inner" bash "$@"
fi
if command -v sudo >/dev/null 2>&1 && sudo -n true 2>/dev/null; then
  user="$(id -un)"
  exec sudo -n unshare -n -- bash -c "ip link set lo up; exec sudo -n -u '$user' env PATH='$PATH' HOME='$HOME' GOPATH='$(go env GOPATH)' GOCACHE='$(go env GOCACHE)' GOMODCACHE='$(go env GOMODCACHE)' GOPROXY=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local \"\$@\"" bash "$@"
fi
echo "offline.sh: cannot create an isolated network namespace (need unprivileged user namespaces or passwordless sudo)" >&2
exit 2
