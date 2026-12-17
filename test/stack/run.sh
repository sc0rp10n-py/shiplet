#!/usr/bin/env bash
# Installs the real containers in the sandbox of test/e2e/run.sh and uses them
# like an owner would, with a fake GitHub.
#
#   CADDY_REPO=../caddy test/stack/run.sh [go test flags]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

box=shiplet-dind
inside() { docker exec -i "$box" "$@"; }
# Creates the sandbox when needed and starts Caddy; runs no test.
./test/e2e/run.sh -test.run NONE >/dev/null

docker compose --env-file test/stack/env build web
docker save shiplet:local | inside docker load

out="$(mktemp -d)"; trap 'rm -rf "$out"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH="$(docker version --format '{{.Server.Arch}}')" \
  go test -c -tags stack -o "$out/stack.test" ./test/stack
mkdir "$out/shiplet"
cp docker-compose.yml "$out/shiplet/"
cp test/stack/env "$out/shiplet/.env"
cp test/stack/override.yml "$out/shiplet/docker-compose.override.yml"
cp -R examples "$out/examples"

inside sh -c '
  if [ -d /work/stack/shiplet ]; then cd /work/stack/shiplet && docker compose down; fi >/dev/null 2>&1
  docker ps -aq --filter label=shiplet.project=shop | xargs -r docker rm -f >/dev/null
  rm -rf /work/stack /var/lib/shiplet /etc/shiplet && mkdir -p /work/stack
  # An address of its own for the fake GitHub, reachable from containers.
  ip addr add 10.99.0.1/32 dev lo 2>/dev/null || true'
COPYFILE_DISABLE=1 tar -C "$out" -cf - . | inside tar -xf - -C /work/stack
inside env STACK_PAUSE="${STACK_PAUSE:-}" SHIPLET_EXAMPLES=/work/stack/examples /work/stack/stack.test -test.v -test.timeout 30m "$@"
