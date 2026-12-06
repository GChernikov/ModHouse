#!/bin/sh
# Runs server_probe.sql on each release given (default: the releases of the PR matrix
# and 26.11), one throw-away container at a time; the output of each release goes to
# out/<release>.txt next to this script.
set -eu
dir=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$dir/out"
for v in ${*:-25.5 26.3 26.10 26.11}; do
	name=mhres-probe-$(echo "$v" | tr . -)
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker run -d --name "$name" -e CLICKHOUSE_SKIP_USER_SETUP=1 "clickhouse/clickhouse-server:$v" >/dev/null
	i=0
	until docker exec "$name" clickhouse-client -q 'SELECT 1' >/dev/null 2>&1; do
		i=$((i + 1)); [ "$i" -gt 60 ] && { echo "$v: no answer" >&2; exit 1; }
		sleep 1
	done
	{
		docker exec "$name" clickhouse-client -q 'SELECT version()'
		docker exec -i "$name" clickhouse-client --multiquery --ignore-error <"$dir/server_probe.sql" 2>&1
	} >"$dir/out/$v.txt" || true
	docker rm -f "$name" >/dev/null
	echo "$v: $dir/out/$v.txt"
done
