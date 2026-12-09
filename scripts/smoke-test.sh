#!/usr/bin/env bash
# Smoke-tests a built image: runs it with a volume, waits for Docker to mark it
# healthy, and checks /healthz reports the expected version. It covers the
# packaging only (version injection, non-root user writing to the volume,
# HEALTHCHECK), not the server's logic.
#
# Usage: scripts/smoke-test.sh <image> <expected-version>
set -euo pipefail

image=${1:?usage: smoke-test.sh <image> <expected-version>}
want_version=${2:?usage: smoke-test.sh <image> <expected-version>}
name="acar-smoke-$$"
volume="acar-smoke-$$"

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker run -d --name "$name" -v "$volume:/data" -p 127.0.0.1::8080 \
  --health-interval=1s --health-start-period=30s "$image" >/dev/null

status=starting
for _ in $(seq 1 30); do
  status=$(docker inspect -f '{{.State.Health.Status}}' "$name")
  [ "$status" != starting ] && break
  sleep 1
done
if [ "$status" != healthy ]; then
  echo "container is $status, want healthy" >&2
  docker logs "$name" >&2
  exit 1
fi

port=$(docker port "$name" 8080/tcp | head -n1 | sed 's/.*://')
body=$(curl -fsS "http://127.0.0.1:$port/healthz")
echo "GET /healthz: $body"
if ! grep -q "\"status\":\"ok\"" <<<"$body" || ! grep -q "\"version\":\"$want_version\"" <<<"$body"; then
  echo "want status ok and version $want_version" >&2
  exit 1
fi

user=$(docker inspect -f '{{.Config.User}}' "$name")
case "$user" in ""|root|0|0:*|root:*) echo "image runs as root ($user)" >&2; exit 1 ;; esac

docker exec "$name" /acar-server healthcheck >/dev/null
echo "smoke test passed: $image is healthy, runs as $user, reports version $want_version"
