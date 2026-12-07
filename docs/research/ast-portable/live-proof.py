#!/usr/bin/env python3
"""Check the Go prototype using actual SHOW CREATE and isolated loopback resources."""
import json
import os
import re
import subprocess
import tempfile

def ch(sql):
    return subprocess.check_output(["docker","exec","ast-ch","clickhouse-client",
                                    "--database","ast_test","--query",sql],
                                   text=True, stderr=subprocess.STDOUT).strip()

def show(kind,name):
    return ch(f"SHOW CREATE {kind} {name} FORMAT TSVRaw")

def export(ddl, name, expected, want):
    fixture = [{"Name": name, "SQL": ddl, "Vars": expected, "Want": want}]
    with tempfile.NamedTemporaryFile(mode="w",suffix=".json") as f:
        json.dump(fixture,f); f.flush()
        output=subprocess.check_output(["/tmp/ast-portable",f.name],text=True)
    print(output,end="")
    return json.loads(output[output.index("{"):])

def render(sql, values):
    def sub(m):
        v=values[m.group(1)]
        assert re.fullmatch(r"[a-zA-Z0-9_.:-]+",v), "synthetic values only"
        return v
    return re.sub(r"\$\{([A-Z0-9_]+)\}",sub,sql)

ch("CREATE TABLE src (id UInt64, v String) ENGINE = Memory")
ch("INSERT INTO src VALUES (1, 'hello')")
# The isolated default user has no password. For the dictionary use a real,
# synthetic password and explicitly exercise the lookup before/after restore.
ch("CREATE USER mh_reader IDENTIFIED WITH sha256_password BY 'synthetic-old-password'")
ch("GRANT SELECT ON ast_test.src TO mh_reader")
ch("CREATE DICTIONARY d (id UInt64, v String) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '127.0.0.1' PORT 9000 USER 'mh_reader' PASSWORD 'synthetic-old-password' DB 'ast_test' TABLE 'src')) LIFETIME(0) LAYOUT(HASHED())")
assert ch("SELECT dictGet('ast_test.d','v',toUInt64(1))")=="hello"
ddl=show("DICTIONARY","d")
result=export(ddl,"live dictionary",2,["D_SOURCE_HOST","D_SOURCE_PASSWORD"])
assert "synthetic-old-password" not in json.dumps(result)
assert "[HIDDEN]" not in result["SQL"]
ch("DROP DICTIONARY d SYNC")
ch("ALTER USER mh_reader IDENTIFIED WITH sha256_password BY 'synthetic-new-password'")
ch(render(result["SQL"],{"D_SOURCE_HOST":"127.0.0.1","D_SOURCE_PASSWORD":"synthetic-new-password"}))
assert ch("SELECT dictGet('ast_test.d','v',toUInt64(1))")=="hello"
print("PASS live dictionary export, restore with changed password, dictGet")

# No consumer view or external resource; broker addresses are loopback only.
ch("CREATE TABLE k (s String) ENGINE = Kafka SETTINGS kafka_broker_list='127.0.0.1:1', kafka_topic_list='events', kafka_group_name='ast_proof', kafka_format='JSONEachRow'")
result=export(show("TABLE","k"),"live Kafka",1,["K_KAFKA_BROKER_LIST"])
ch("DROP TABLE k SYNC")
ch(render(result["SQL"],{"K_KAFKA_BROKER_LIST":"127.0.0.1:2"}))
restored=show("TABLE","k")
assert "127.0.0.1:2" in restored and "ast_proof" in restored and "events" in restored
print("PASS live Kafka export and restore with changed broker")
