//go:build integration && corpus && research

package engine_test

import (
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TestResearchIndependentProofGate shows why validating the source lock must
// not be the final step before returning a candidate for publication.
func TestResearchIndependentProofGate(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	vars := engine.Vars{"CH_DB": dbName(t, a)}
	newEngine := func(db *sql.DB, project fstest.MapFS, values engine.Vars) *engine.Engine {
		return testEngine(t, env, db, project, engine.WithVars(values), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	execOK(t, a, "CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id")
	execOK(t, a, "CREATE TABLE lc_probe (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1")
	raw, err := newEngine(a, fsys, vars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	portable, err := newEngine(a, fsys, vars).Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	if err := newEngine(a, withDump(fsys, raw), vars).CheckSchemaLock(ctx); err != nil {
		t.Fatalf("expected source lock to pass despite missing CREATE-only setting: %v", err)
	}
	restore := func(candidate *engine.Dump, values engine.Vars) error {
		b := chtest.Database(t, env)
		targetValues := maps.Clone(values)
		targetValues["CH_DB"] = dbName(t, b)
		target := newEngine(b, withDump(fsys, candidate), targetValues)
		if _, err := target.Install(ctx); err != nil {
			return fmt.Errorf("scratch restore: %w", err)
		}
		if err := target.CheckSchemaLock(ctx); err != nil {
			return fmt.Errorf("scratch lock: %w", err)
		}
		rep, err := engine.Diff(ctx, a, b)
		if err != nil {
			return err
		}
		if !rep.OK() {
			return fmt.Errorf("scratch diff is not equivalent")
		}
		return nil
	}
	validate := func(candidate *engine.Dump, values engine.Vars) error {
		if err := newEngine(a, withDump(fsys, candidate), values).CheckSchemaLock(ctx); err != nil {
			return err
		}
		return restore(candidate, values)
	}
	candidate, _, err := researchReconcile(ctx, nil, raw, portable, "CH_DB", vars, validate)
	if candidate != nil || err == nil || !strings.Contains(err.Error(), "scratch restore") {
		t.Fatalf("expected refusal at scratch restore after source lock passed, got %v", err)
	}
	// Supply only the omitted creation fact explicitly, leaving the canonical
	// lock unchanged. This is a synthetic declaration, not a history heuristic.
	for i, f := range raw.Files {
		if f.Object == "lc_probe" {
			if strings.Contains(string(f.Content), "allow_suspicious_low_cardinality_types") {
				t.Fatal("catalog unexpectedly retained the creation-only setting")
			}
			raw.Files[i].Content = []byte("CREATE TABLE lc_probe (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1")
		}
	}
	candidate, _, err = researchReconcile(ctx, nil, raw, portable, "CH_DB", vars, validate)
	if err != nil || candidate == nil {
		t.Fatalf("explicit creation fact should allow restore and diff: %v", err)
	}
	t.Log("source lock alone passed; scratch restore refused missing CREATE-only setting; explicit fact allowed full proof")
}

// TestResearchIndependentMaskedDictionary isolates the credential contract.
// A matching masked lock is not evidence that an operator supplied the right
// password. The secret is supplied out of band; the test never prints it.
func TestResearchIndependentMaskedDictionary(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	db := dbName(t, a)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	newEngine := func(conn *sql.DB, project fstest.MapFS, values engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, project, engine.WithVars(values), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	execOK(t, a, "CREATE TABLE countries (id UInt64, name String) ENGINE = MergeTree ORDER BY id")
	execOK(t, a, "CREATE DICTIONARY dict_countries (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD 'modhouse' DB "+sqlfile.QuoteString(db)+" QUERY "+sqlfile.QuoteString("SELECT id, name FROM "+sqlfile.QuoteName(db)+".countries")+")) LIFETIME(0) LAYOUT(FLAT())")
	baseVars := engine.Vars{"CH_DB": db, "DICT_USER": "default"}
	d, err := newEngine(a, fsys, baseVars).Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal("portable dictionary dump failed")
	}
	secretName := ""
	for _, v := range d.Portable.Variables {
		if v.Object == "dict_countries" && v.Place == "source.password" {
			if !v.Required || v.Value != "" {
				t.Fatal("masked password must be required, with no default")
			}
			secretName = v.Name
		}
	}
	if secretName == "" {
		t.Fatal("portable dump did not identify the password")
	}
	for i, f := range d.Files {
		if f.Object != "dict_countries" {
			continue
		}
		content, err := ddl.Bind(string(f.Content), map[string]string{"source.user": "'${DICT_USER}'"}, false)
		if err != nil {
			t.Fatal("dictionary user binding failed")
		}
		entry := d.Lock.Objects[f.Object]
		entry.DDL, err = ddl.Bind(entry.DDL, map[string]string{"source.user": "'${DICT_USER}'"}, true)
		if err != nil {
			t.Fatal("dictionary user lock binding failed")
		}
		d.Files[i].Content = []byte(content)
		d.Lock.Objects[f.Object] = entry
		if strings.Contains(content, "[HIDDEN]") || !strings.Contains(content, "${"+secretName+"}") ||
			strings.Contains(content, db) {
			t.Fatal("dictionary file should contain required password and portable database reference")
		}
		if !strings.Contains(entry.DDL, "[HIDDEN]") {
			t.Fatal("lock should retain masked password")
		}
	}
	module := withDump(fsys, d)
	correct := maps.Clone(baseVars)
	correct[secretName] = "modhouse"
	wrong := maps.Clone(correct)
	wrong[secretName] = "synthetic_wrong_password"
	if err := newEngine(a, module, correct).CheckSchemaLock(ctx); err != nil {
		t.Fatal("source lock rejected known credential profile")
	}
	if err := newEngine(a, module, wrong).CheckSchemaLock(ctx); err != nil {
		t.Fatal("expected source lock to be unable to distinguish masked password")
	}
	// The explicit caller-supplied credential is necessary for installation;
	// the masked lock by itself cannot establish that it is correct.
	b := chtest.Database(t, env)
	targetValues := maps.Clone(correct)
	targetValues["CH_DB"] = dbName(t, b)
	target := newEngine(b, module, targetValues)
	if _, err := target.Install(ctx); err != nil {
		t.Fatal("dictionary restore with supplied credentials failed")
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal("restored dictionary lock failed")
	}
	execOK(t, b, "INSERT INTO countries VALUES (1, 'fr')")
	execOK(t, b, "SYSTEM RELOAD DICTIONARY dict_countries")
	if got := chtest.Strings(t, b, "SELECT dictGet('"+dbName(t, b)+".dict_countries', 'name', toUInt64(1))"); len(got) != 1 || got[0] != "fr" {
		t.Fatal("restored dictionary did not read target data")
	}
	t.Log("portable dictionary restored with explicit credentials and database-qualified query; wrong password still passed masked source lock")
}
