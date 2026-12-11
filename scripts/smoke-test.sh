#!/usr/bin/env bash
# Smoke-tests a built image: runs it with a volume, waits for Docker to mark it
# healthy, checks /healthz reports the expected version, then creates an Admin,
# pairs a fake Device and sends a fake Segment with curl. It covers the
# packaging (version injection, non-root user writing to the volume,
# HEALTHCHECK, embedded pages) and one path through the server, not the
# server's logic.
#
# Usage: scripts/smoke-test.sh <image> <expected-version>
set -euo pipefail

image=${1:?usage: smoke-test.sh <image> <expected-version>}
want_version=${2:?usage: smoke-test.sh <image> <expected-version>}
name="acar-smoke-$$"
volume="acar-smoke-$$"
jar=$(mktemp)

cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null 2>&1 || true
  rm -f "$jar"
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

# Create the first Admin with the setup code from the logs, then pair a fake
# Device as the app would.
base="http://127.0.0.1:$port"
code=$(docker logs "$name" 2>&1 | grep -o 'saisissez le code [0-9A-Z-]*' | tail -n1 | awk '{print $NF}')
password="smoke test password"
curl -fsS -o /dev/null -c "$jar" -b "$jar" --data-urlencode "code=$code" -d username=smoke \
  --data-urlencode "password=$password" --data-urlencode "password_confirm=$password" "$base/setup"
page=$(curl -fsS -c "$jar" -b "$jar" --data-urlencode "name=Smoke test" --data-urlencode "address=$base" \
  "$base/appareils/appairer")
uri=$(grep -o 'acar://pair?[^<]*' <<<"$page" | sed 's/&amp;/\&/g')
pairing_token=$(sed -n 's/.*[?&]t=\([^&]*\).*/\1/p' <<<"$uri")
if [ -z "$pairing_token" ] || ! grep -q '<svg class="qr"' <<<"$page"; then
  echo "the pairing page shows no QR code or pairing link" >&2
  exit 1
fi
upload_token=$(head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n')
status=$(curl -sS -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  -d "{\"pairing_token\":\"$pairing_token\",\"upload_token\":\"$upload_token\",\"model\":\"curl\",\"app_version\":\"smoke\"}" \
  "$base/api/v1/pairing")
if [ "$status" != 201 ]; then
  echo "POST /api/v1/pairing answered $status, want 201" >&2
  exit 1
fi
if ! curl -fsS -b "$jar" "$base/appareils" | grep -q '<td>Smoke test</td>'; then
  echo "the paired Device is not in the list" >&2
  exit 1
fi

# Send a fake Segment with the Device's token: the route is there and lets the
# Device in, and the file is refused as no Segment.
fake=$(mktemp)
printf 'not a Segment' >"$fake"
digest=$(openssl dgst -sha256 -binary "$fake" | base64)
answer=$(curl -sS -w '%{http_code}' -H "Authorization: Bearer $upload_token" \
  -H 'Content-Type: application/octet-stream' -H "Content-Digest: sha-256=:$digest:" \
  --data-binary "@$fake" "$base/api/v1/segments" | tr -d '\n')
rm -f "$fake"
if [ "$answer" != '{"error":"segment_invalid"}400' ]; then
  echo "POST /api/v1/segments answered $answer, want 400 segment_invalid" >&2
  exit 1
fi

echo "smoke test passed: $image is healthy, runs as $user, reports version $want_version, pairs a Device, takes Segments"
