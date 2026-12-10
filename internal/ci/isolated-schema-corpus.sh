#!/usr/bin/env bash
# Linux research runner: acquire inputs on the host, then run ClickHouse
# and the compiled corpus tests with loopback networking only.
set -euo pipefail

image=clickhouse/clickhouse-server:25.5
work="$(mktemp -d)"
server=""
cleanup() {
  status=$?
  if [[ -n "$server" ]]; then
    if [[ "$status" != 0 ]]; then
      docker logs --tail 100 "$server" || true
    fi
    docker rm -fv "$server" >/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT

CGO_ENABLED=0 go test -c -tags integration,corpus -o "$work/engine.test" ./internal/engine
MODHOUSE_CORPUS_PREFETCH=1 MODHOUSE_CORPUS_CACHE="$work/corpus" \
  "$work/engine.test" -test.v -test.run '^TestIndependentCorpusPrefetch$' -test.timeout=10m

# No published ports, no host bind mounts, no production credentials.
docker pull "$image"
server="$(docker run -d --network none --cap-drop NET_RAW \
  --security-opt no-new-privileges \
  --env CLICKHOUSE_DB=modhouse --env CLICKHOUSE_USER=default \
  --env CLICKHOUSE_PASSWORD=modhouse --env CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1 \
  --ulimit nofile=262144:262144 "$image")"
[[ "$(docker inspect --format '{{.HostConfig.NetworkMode}}' "$server")" == none ]]
[[ -z "$(docker inspect --format '{{range .Mounts}}{{if eq .Type "bind"}}{{.Destination}}{{end}}{{end}}' "$server")" ]]
ready=false
for _ in {1..90}; do
  if [[ "$(docker exec "$server" clickhouse-client --host 127.0.0.1 --password modhouse \
    --query "SELECT count() FROM system.databases WHERE name = 'modhouse'" 2>/dev/null || true)" == 1 ]]; then
    ready=true
    break
  fi
  sleep 1
done
[[ "$ready" == true ]]

# The binary shares only the server's network namespace. Its filesystem
# remains separate and read-only except /tmp. Do not forward GITHUB_TOKEN,
# the host environment, the repository, or the Docker socket.
docker run --rm --network "container:$server" --cap-drop ALL \
  --security-opt no-new-privileges --read-only --tmpfs /tmp:rw,nosuid,nodev \
  --user "$(id -u):$(id -g)" --mount "type=bind,src=$work,dst=/work,readonly" \
  --env MODHOUSE_ISOLATED_CORPUS=1 --env MODHOUSE_CORPUS_CACHE=/work/corpus \
  --env MODHOUSE_TEST_DSN=clickhouse://default:modhouse@127.0.0.1:9000/modhouse \
  --env MODHOUSE_TEST_REPLICA_DSNS=clickhouse://default:modhouse@127.0.0.1:9000/modhouse \
  --env MODHOUSE_TEST_TOPOLOGY=single --env MODHOUSE_TEST_CLUSTER=modhouse \
  --env MODHOUSE_TEST_HTTP_URL=http://127.0.0.1:8123 --env MODHOUSE_TEST_SHARDS=1 \
  --entrypoint /work/engine.test "$image" \
  -test.v -test.parallel=1 -test.timeout=20m -test.run '^Test(IndependentSchema.*|IndependentCorpusAdmission)$'
