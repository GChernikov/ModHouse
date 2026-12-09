#!/usr/bin/env bash
# Exercise the exact images produced by the snapshot, not another Docker build.
set -euo pipefail

version=$(jq -er '.version' dist/metadata.json)
image=ghcr.io/gchernikov/modhouse:v"$version"

for arch in amd64 arm64; do
    ref="$image-$arch"
    test "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$ref")" = "linux/$arch"
    test "$(docker run --rm --platform "linux/$arch" "$ref" version)" = "$version"
    docker run --rm --platform "linux/$arch" --entrypoint git "$ref" --version
    docker run --rm --platform "linux/$arch" --entrypoint test "$ref" -s /etc/ssl/certs/ca-certificates.crt
    test "$(docker run --rm --platform "linux/$arch" --entrypoint id "$ref" -u)" = 65532
done

# Linux runner: host networking reaches the starter's mapped ClickHouse ports.
# The numeric host UID also lets Git trust the checkout and keeps generated
# files owned by the caller rather than root or the image's default user.
project=$(mktemp -d)
cleanup() {
    docker compose down -v
    rm -rf "$project"
}
cp -a examples/starter/. "$project/"
cd "$project"
trap cleanup EXIT
git init -q -b main
git add .
git -c user.name=CI -c user.email=ci@example.invalid commit -qm base
git switch -qc change
docker compose up -d --wait

modhouse() {
    docker run --rm --network host --user "$(id -u):$(id -g)" \
        --env-file .env --volume "$PWD:/workspace" "$image-amd64" "$@"
}
modhouse lint
modhouse install
modhouse test

cat > modules/events/migrations/20990101000000_events_source.sql <<'SQL'
-- +modhouse up
ALTER TABLE events ADD COLUMN IF NOT EXISTS source LowCardinality(String) DEFAULT '';

-- +modhouse down
ALTER TABLE events DROP COLUMN IF EXISTS source;
SQL
modhouse schema refresh --module events
modhouse check --base-ref main
modhouse install
git diff --exit-code -- modules/analytics/schema.lock
test -n "$(git diff --name-only -- modules/events/schema.lock)"
test "$(stat -c '%u' modules/events/schema.lock)" = "$(id -u)"
