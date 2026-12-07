#!/usr/bin/env python3
"""Research only: run AST-produced templates and independent ALTERs on real ClickHouse."""
import json
import re
import subprocess
import sys

rows = {r["name"]: r for r in json.load(open(sys.argv[1]))["results"]}
def ch(sql, database="ast_test"):
    return subprocess.check_output(
        ["docker", "exec", "ast-ch", "clickhouse-client", "--database", database, "--query", sql],
        text=True, stderr=subprocess.STDOUT
    ).strip()
def render(template, variables):
    return re.sub(r"\$\{([A-Z_]+)\}", lambda m: str(variables[m.group(1)]), template)

table = "CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id"
# Independent migration baseline; the generated SQL comes from the previous CI report.
cases = [
    ("same concrete value, distinct bindings", table + " SETTINGS parts_to_throw_insert = 1500, parts_to_delay_insert = 300",
     lambda v: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = {LIMIT_A}, parts_to_delay_insert = {LIMIT_B}".format(**v),
     [{"LIMIT_A": 1800, "LIMIT_B": 400}, {"LIMIT_A": 2000, "LIMIT_B": 500}]),
    ("same value, one selected slot", table + " SETTINGS parts_to_throw_insert = 1500, parts_to_delay_insert = 300",
     lambda v: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = {LIMIT_A}".format(**v),
     [{"LIMIT_A": 1800}, {"LIMIT_A": 2000}]),
    ("ttl whole expression", table + " TTL d + INTERVAL 30 DAY",
     lambda v: "ALTER TABLE t MODIFY TTL d + INTERVAL {DAYS} DAY".format(**v),
     [{"DAYS": 7}, {"DAYS": 45}]),
    ("uint64 precision unchanged", table + " SETTINGS max_bytes_to_merge_at_max_space_in_pool = 18446744073709551615, parts_to_throw_insert = 3000",
     lambda v: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = {LIMIT}".format(**v),
     [{"LIMIT": 3500}, {"LIMIT": 4000}]),
]
print("ClickHouse", ch("SELECT version()", "default"), flush=True)
ch("CREATE DATABASE IF NOT EXISTS ast_test", "default")
failed = 0
for name, base, alter, environments in cases:
    for values in environments:
        try:
            row = rows[name]
            assert row["status"] == "pass", row
            ch("DROP TABLE IF EXISTS t SYNC")
            ch(base)
            ch(alter(values))
            upgrade = ch("SHOW CREATE TABLE t FORMAT TSVRaw")
            ch("DROP TABLE t SYNC")
            ch(render(row["sql"], values))
            fresh = ch("SHOW CREATE TABLE t FORMAT TSVRaw")
            assert fresh == upgrade, json.dumps({"upgrade": upgrade, "fresh": fresh})
            print("PASS", name, values, flush=True)
        except (AssertionError, KeyError, subprocess.CalledProcessError) as e:
            failed += 1
            print("FAIL", name, values, getattr(e, "output", str(e)), flush=True)
        finally:
            ch("DROP TABLE IF EXISTS t SYNC")
sys.exit(bool(failed))
