#!/usr/bin/env bash
# Runs the engine tests inside a throwaway Linux machine (Docker-in-Docker)
# with a real Caddy, so nothing on this computer is touched.
#
#   CADDY_REPO=../caddy test/e2e/run.sh [go test flags, e.g. -test.run Rollback]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

box=shiplet-dind
: "${CADDY_REPO:?set CADDY_REPO to a copy of the Caddy repo}"
arch="$(docker version --format '{{.Server.Arch}}')"
inside() { docker exec -i "$box" "$@"; }

if ! docker inspect "$box" >/dev/null 2>&1; then
  docker run -d --privileged --name "$box" -v shiplet-dind-data:/var/lib/docker \
    docker:29-dind dockerd --host unix:///var/run/docker.sock >/dev/null
fi
docker start "$box" >/dev/null
until inside docker info >/dev/null 2>&1; do sleep 1; done
inside sh -c 'command -v bash make curl git flock >/dev/null && flock --version >/dev/null 2>&1 || apk add -q bash make curl git flock'
if ! inside test -d /opt/caddy; then
  tar -C "$CADDY_REPO" --exclude .git --exclude data --exclude .env -cf - . | inside sh -c 'mkdir -p /opt/caddy && tar -xf - -C /opt/caddy --no-same-owner'
  inside make -C /opt/caddy init EMAIL=test@example.com
fi
inside make -C /opt/caddy up >/dev/null 2>&1

export CGO_ENABLED=0 GOOS=linux GOARCH="$arch"
out="$(mktemp -d)"; trap 'rm -rf "$out"' EXIT
go build -o "$out/shiplet" ./cmd/shiplet
go test -c -tags e2e -o "$out/e2e.test" ./test/e2e
cp -R examples "$out/examples"
COPYFILE_DISABLE=1 tar -C "$out" -cf - . | inside sh -c 'rm -rf /work/e2e && mkdir -p /work/e2e && tar -xf - -C /work/e2e'
inside rm -rf /var/lib/shiplet-e2e /etc/shiplet-e2e
inside env SHIPLET_BIN=/work/e2e/shiplet SHIPLET_EXAMPLES=/work/e2e/examples \
  /work/e2e/e2e.test -test.v -test.timeout 60m "$@"
