#!/usr/bin/env python3
"""Distinguish unsupported SQL syntax from limitations of WASM."""
import subprocess
def query(sql):
    r=subprocess.run(["docker","exec","ast-ch","clickhouse-client","--query",sql],text=True,capture_output=True)
    return r.returncode,r.stdout.strip(),r.stderr.strip()
def must(sql):
    code,out,err=query(sql)
    if code: raise RuntimeError(err)
    return out
print("version",must("SELECT version()"),flush=True)
must("CREATE TABLE default.t (id UInt64, d Date) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert=3000, parts_to_delay_insert=500")
cases=[
 ("table IF EXISTS","ALTER TABLE IF EXISTS t MODIFY SETTING parts_to_throw_insert=4000"),
 ("mixed modify reset","ALTER TABLE t MODIFY SETTING parts_to_throw_insert=4000, parts_to_delay_insert=600, RESET SETTING parts_to_delay_insert"),
 ("control modify","ALTER TABLE t MODIFY SETTING parts_to_throw_insert=4000, parts_to_delay_insert=600"),
 ("control reset","ALTER TABLE t RESET SETTING parts_to_delay_insert"),
 ("control mixed other","ALTER TABLE t ADD COLUMN v UInt8, MODIFY TTL d + INTERVAL 7 DAY"),
]
for name,sql in cases:
    code,out,err=query("EXPLAIN AST "+sql)
    print("PARSE",name,"accepted" if code==0 else "rejected",err[:300],flush=True)
    code,out,err=query(sql)
    print("EXECUTE",name,"accepted" if code==0 else "rejected",err[:300],flush=True)
    if name.startswith("control") and code: raise RuntimeError(err)
