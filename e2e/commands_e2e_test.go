//go:build e2e

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// outcomes every command is run with (docs/ROADMAP.md, H16, "The contract"); a command
// that reaches no database has no outcome unavailable, version reads no config either.
const (
	success     = "success"
	findings    = "findings"
	usage       = "usage"
	badConfig   = "config"
	unavailable = "unavailable"
	refused     = "refused"
	sqlFailure  = "sql"
)

// commands are the commands of the binary with arguments that run them: every command
// of the golden file of the JSON document (internal/cli/testdata/document.golden), so a
// new command fails TestCommands until it is listed here.
var commands = map[string][]string{
	"version":  {"version"},
	"lint":     {"lint"},
	"plan":     {"plan"},
	"install":  {"install"},
	"adopt":    {"adopt"},
	"rollback": {"rollback"},
	"reapply":  {"reapply", "20260101000000"},
	"verify":   {"verify"},
	"status":   {"status"},
	"diff":     {"diff"}, // --source and --target added
	// the same module without migrations (export.yaml): a dump takes no module with them
	"schema dump":       {"schema", "dump", "--config", "export.yaml", "--module", "core", "--out", "dump"},
	"schema refresh":    {"schema", "refresh", "--base-ref", "base"},
	"schema install":    {"schema", "install"},
	"schema render":     {"schema", "render", "--out", "rendered.sql"},
	"test":              {"test"},
	"check":             {"check", "--base-ref", "base"},
	"check consistency": {"check", "consistency", "--base-ref", "base"},
}

// offline are the commands that reach no database.
var offline = []string{"version", "lint"}

// writing are the commands that write the journal of the database (steps).
var writing = []string{"install", "adopt", "rollback", "reapply"}

const downDSN = "clickhouse://127.0.0.1:1/x?dial_timeout=1s"

// TestCommands: every command of the binary crossed with the outcomes success, findings,
// a refusal, an SQL failure, bad usage, a bad config and an unavailable server, in both
// formats, on a real ClickHouse (docs/spec/OUTPUT.md, "Output"). With --format json stdout
// is one document whose paths are those of the golden file, the report the same
// document, every line of stderr with --log-format json a record; with --format text
// the same exit code and the error on stderr.
func TestCommands(t *testing.T) {
	r := newCommandRun(t)
	a := r.env.DSN
	for _, cmd := range slices.Sorted(maps.Keys(commands)) {
		args := r.args(cmd, a)
		r.check(cmd, usage, 1, "usage", a, false, append(slices.Clone(args), "--no-such-flag")...)
		if cmd != "version" {
			r.check(cmd, badConfig, 1, "config_invalid", a, false, append(slices.Clone(args), "--config", "missing.yaml")...)
		}
		if !slices.Contains(offline, cmd) {
			r.check(cmd, unavailable, 1, "database_unavailable", downDSN, false, r.args(cmd, downDSN)...)
		}
	}

	// The project: schema.lock written by schema refresh, a base ref with it.
	r.check("schema refresh", success, 0, "", a, true, r.args("schema refresh", a)...)
	r.git("add", ".")
	r.git("commit", "-q", "-m", "lock")
	r.git("tag", "-f", "base")

	// A fresh database.
	r.check("version", success, 0, "", a, false, "version")
	r.check("lint", success, 0, "", a, false, "lint")
	r.check("plan", success, 0, "", a, false, "plan")
	r.check("status", success, 0, "", a, false, "status")
	r.check("verify", findings, 2, "verify_failed", a, false, "verify")
	r.check("rollback", refused, 1, "rollback_refused", a, false, "rollback")
	r.check("reapply", refused, 1, "rollback_refused", a, false, "reapply", "20260101000000")
	r.check("install", success, 0, "", a, false, "install", "--dry-run")
	r.check("install", success, 0, "", a, true, "install")

	// The installed database.
	r.check("install", success, 0, "", a, false, "install")
	r.check("verify", success, 0, "", a, false, "verify")
	r.check("status", success, 0, "", a, false, "status")
	r.check("test", success, 0, "", a, false, "test")
	r.check("diff", success, 0, "", a, false, r.args("diff", a)...)
	r.check("schema dump", success, 0, "", a, false, r.args("schema dump", a)...)
	r.check("schema dump", refused, 2, "dump_refused", a, false, "schema", "dump", "--module", "core")
	r.check("schema render", success, 0, "", a, false, r.args("schema render", a)...)
	r.check("schema install", findings, 2, "target_not_empty", a, false, r.args("schema install", a)...)
	empty, _ := chtest.NewDatabase(t, r.env)
	r.check("schema install", success, 0, "", empty.DSN, true, r.args("schema install", empty.DSN)...)
	r.check("check consistency", success, 0, "", a, false, r.args("check consistency", a)...)
	r.check("check", success, 0, "", a, false, r.args("check", a)...)
	r.check("adopt", refused, 2, "adopt_refused", a, false, "adopt")
	r.check("reapply", refused, 2, "no_down", a, false, "reapply", "20260101000000")

	// A new migration applied, then edited: plan and install refuse, reapply runs it again,
	// rollback runs its Down. Pending, it is not in schema/: inconsistent.
	u := "modules/core/migrations/20260102000000_u.sql"
	r.write(u, "CREATE TABLE IF NOT EXISTS u @on (id UInt64) ENGINE = @replicated(u) ORDER BY id;\n"+
		"-- +modhouse down\nDROP TABLE IF EXISTS u @on SYNC;\n")
	r.check("install", success, 0, "", a, true, "install")
	r.write(u, "CREATE TABLE IF NOT EXISTS u @on (id UInt64) ENGINE = @replicated(u) ORDER BY id;\nSELECT 1;\n"+
		"-- +modhouse down\nDROP TABLE IF EXISTS u @on SYNC;\n")
	r.check("plan", findings, 2, "migration_edited", a, false, "plan")
	r.check("install", findings, 2, "migration_edited", a, false, "install")
	r.check("reapply", success, 0, "", a, true, "reapply", "20260102000000")
	r.check("reapply", refused, 2, "migration_unchanged", a, false, "reapply", "20260102000000")
	r.check("rollback", success, 0, "", a, true, "rollback")
	r.check("check consistency", findings, 2, "inconsistent", a, false, r.args("check consistency", a)...)
	r.check("check", findings, 2, "lint_failed", a, false, r.args("check", a)...) // schema_lock_current
	r.remove(u)

	// Findings of the files and of the tests.
	r.write("modules/core/migrations/bad_name.sql", "SELECT 1;\n")
	r.check("lint", findings, 2, "lint_failed", a, false, "lint")
	r.check("install", findings, 2, "project_errors", a, false, "install")
	r.remove("modules/core/migrations/bad_name.sql")
	contract := "modules/core/tests/contracts/t_v.csv"
	r.write(contract, "name,type\nid,String\n")
	r.check("test", findings, 2, "tests_failed", a, false, "test")
	r.write(contract, "name,type\nid,UInt64\n")
	b, _ := chtest.NewDatabase(t, r.env)
	r.check("diff", findings, 2, "databases_differ", a, false, "diff", "--source", a, "--target", b.DSN)

	// A statement the server refuses: in Up (install), in Down (rollback).
	bad := "modules/core/migrations/20260103000000_bad.sql"
	r.write(bad, "SELECT 1;\n-- +modhouse down\nSELECT id FROM no_such_table;\n")
	r.write("modules/core/migrations/20260104000000_bad.sql", "SELECT id FROM no_such_table;\n")
	r.check("install", sqlFailure, 1, "sql_failed", a, true, "install")
	r.remove("modules/core/migrations/20260104000000_bad.sql")
	r.check("rollback", sqlFailure, 1, "sql_failed", a, true, "rollback")
	// The failed Down left the version pending (STATE_TABLES.md): applied again, edited.
	r.check("install", success, 0, "", a, true, "install")
	r.write(bad, "SELECT 2;\n-- +modhouse down\nSELECT id FROM no_such_table;\n")
	r.check("reapply", sqlFailure, 1, "sql_failed", a, true, "reapply", "20260103000000")

	// adopt of a database whose objects match schema/, at a baseline: no migration, none
	// in schema.lock.
	for _, f := range []string{"20260101000000_t.sql", "20260103000000_bad.sql"} {
		r.remove("modules/core/migrations/" + f)
	}
	lock := regexp.MustCompile(`(?m)^migration: \d+\n`).ReplaceAllString(r.read("modules/core/schema.lock"), "")
	r.write("modules/core/schema.lock", lock)
	c, cdb := chtest.NewDatabase(t, r.env)
	for _, f := range []string{"t.sql", "t_v.sql"} {
		r.exec(cdb, r.read("modules/core/schema/"+f))
	}
	r.check("adopt", success, 0, "", c.DSN, true, "adopt")

	r.covered()
}

// commandRun is the project of TestCommands, a git repository, run by the binary.
type commandRun struct {
	t      *testing.T
	bin    string
	dir    string
	env    chtest.Env
	golden map[string]map[string]string // command ("document" for every one): path → JSON type
	seen   map[string]map[string]bool   // command → outcomes checked
	// extraEnv is added to the environment of the binary.
	extraEnv []string
}

func newCommandRun(t *testing.T) *commandRun {
	t.Helper()
	env := chtest.LoadEnv(t)
	r := &commandRun{t: t, bin: binary(t), dir: t.TempDir(), golden: readGolden(t), seen: map[string]map[string]bool{}}
	r.env, _ = chtest.NewDatabase(t, env)
	topology := "{mode: single}"
	if env.IsCluster() {
		topology = "{mode: cluster, cluster: '{cluster}'}"
	}
	for config, dir := range map[string]string{"modhouse.yaml": "modules", "export.yaml": "export"} {
		r.write(config, "connection:\n  dsn: \"${COMMANDS_DSN}\"\ntopology: "+topology+
			"\nmodules_dir: "+dir+"\nallow_rollback: true\ntest_environment: true\nlock: {timeout: 1s}\n")
	}
	r.write("export/core/module.yaml", "")
	table := "CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = @replicated(t) ORDER BY id;\n"
	r.write("modules/core/schema/t.sql", table)
	r.write("modules/core/schema/t_v.sql", "CREATE OR REPLACE VIEW t_v @on AS SELECT id FROM t;\n")
	r.write("modules/core/migrations/20260101000000_t.sql", table)
	r.write("modules/core/tests/contracts/t_v.csv", "name,type\nid,UInt64\n")
	r.git("init", "-q", "-b", "main")
	r.git("add", ".")
	r.git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "base")
	r.git("tag", "base")

	return r
}

// args are the arguments of cmd on the database of dsn.
func (r *commandRun) args(cmd, dsn string) []string {
	args := slices.Clone(commands[cmd])
	switch {
	case cmd == "diff":
		return append(args, "--source", dsn, "--target", dsn)
	case dsn != r.env.DSN:
		return append([]string{"--dsn", dsn}, args...)
	}

	return args
}

func (r *commandRun) write(path, content string) {
	r.t.Helper()
	chtest.WriteFiles(r.t, r.dir, map[string]string{path: r.env.SQL(content)})
}

func (r *commandRun) read(path string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, filepath.FromSlash(path)))
	if err != nil {
		r.t.Fatal(err)
	}

	return string(b)
}

func (r *commandRun) remove(path string) {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.dir, filepath.FromSlash(path))); err != nil {
		r.t.Fatal(err)
	}
}

func (r *commandRun) exec(db *sql.DB, q string) {
	r.t.Helper()
	if _, err := db.ExecContext(context.Background(), q); err != nil {
		r.t.Fatal(err)
	}
}

func (r *commandRun) git(args ...string) {
	r.t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// result is the outcome of a run of the binary.
type result struct {
	exit           int
	stdout, stderr []byte
}

func (r *commandRun) run(dsn string, args ...string) result {
	r.t.Helper()
	cmd := exec.CommandContext(context.Background(), r.bin, args...)
	cmd.Dir = r.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(append(cmd.Env, "COMMANDS_DSN="+dsn), r.extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &stdout, &stderr, nil
	res := result{}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			r.t.Fatal(err)
		}
		res.exit = ee.ExitCode()
	}
	res.stdout, res.stderr = stdout.Bytes(), stderr.Bytes()

	return res
}

var runIDPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

// check runs command cmd with args on the database of dsn and requires the exit code
// and the code of the error ("" for success): with --format json, and, unless the run
// changes the database (once), with --format text.
func (r *commandRun) check(cmd, outcome string, exit int, code, dsn string, once bool, args ...string) {
	r.t.Helper()
	if r.seen[cmd] == nil {
		r.seen[cmd] = map[string]bool{}
	}
	r.seen[cmd][outcome] = true
	report := filepath.Join(r.t.TempDir(), "report.json")
	res := r.run(dsn, append(slices.Clone(args), "--format", "json", "--log-format", "json", "--report",
		"json="+report)...)
	fail := func(format string, a ...any) {
		r.t.Helper()
		r.t.Fatalf("%s %v: "+format+"\nstdout: %s\nstderr: %s", append(append([]any{outcome, args}, a...),
			res.stdout, res.stderr)...)
	}
	dec := json.NewDecoder(bytes.NewReader(res.stdout))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		fail("stdout is not a JSON document: %v", err)
	}
	if dec.More() {
		fail("more than one JSON document")
	}
	errCode := ""
	if e, ok := doc["error"].(map[string]any); ok {
		errCode, _ = e["code"].(string)
	}
	id, _ := doc["run_id"].(string)
	if res.exit != exit || errCode != code || doc["ok"] != (exit == 0) || doc["command"] != cmd ||
		doc["format_version"] != json.Number("1") || !runIDPattern.MatchString(id) || (doc["error"] == nil) != (exit == 0) {
		fail("exit %d, code %q; want %d, %q", res.exit, errCode, exit, code)
	}
	messages, ok1 := doc["messages"].([]any)
	steps, ok2 := doc["steps"].([]any)
	if !ok1 || !ok2 {
		fail("messages and steps are arrays")
	}
	if writes := slices.Contains(writing, cmd) && !slices.Contains(args, "--dry-run"); !writes && len(steps) > 0 {
		fail("steps of a run that writes no journal")
	}
	if code != "" {
		if len(messages) == 0 {
			fail("no messages")
		}
		if last, _ := messages[len(messages)-1].(map[string]any); last["code"] != code {
			fail("the error is not the last message")
		}
	}
	r.paths(fail, cmd, doc)
	if saved, err := os.ReadFile(report); err != nil || !bytes.Equal(saved, res.stdout) {
		fail("the report differs from stdout: %v\n%s", err, saved)
	}
	r.stderrRecords(fail, code, res.stderr)

	if once {
		return
	}
	text := r.run(dsn, args...)
	if text.exit != exit || (code != "" && !bytes.Contains(text.stderr, []byte("error: "))) ||
		(code == "" && bytes.Contains(text.stderr, []byte("error: "))) {
		r.t.Fatalf("%s %v, text: exit %d, want %d\nstdout: %s\nstderr: %s", outcome, args, text.exit, exit,
			text.stdout, text.stderr)
	}
}

// stderrRecords requires every line of stderr to be a record of the log, the error the
// last one.
func (r *commandRun) stderrRecords(fail func(string, ...any), code string, stderr []byte) {
	var last map[string]any
	sc := bufio.NewScanner(bytes.NewReader(stderr))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		last = nil
		if err := json.Unmarshal(sc.Bytes(), &last); err != nil || last["level"] == nil || last["msg"] == nil {
			fail("a line of stderr is not a record: %q", sc.Text())
		}
	}
	if code != "" && (last == nil || last["level"] != "error" || last["code"] != code) {
		fail("the last record of stderr is not the error")
	}
}

// paths requires every path of the document to be one of the golden file, of its JSON
// type: the document of every command, the result of cmd.
func (r *commandRun) paths(fail func(string, ...any), cmd string, doc map[string]any) {
	known := maps.Clone(r.golden["document"])
	maps.Copy(known, r.golden[cmd])
	var walk func(path string, v any)
	walk = func(path string, v any) {
		if v == nil {
			return
		}
		want, ok := known[path]
		if !ok {
			fail("path %s is not in the golden file of %s", path, cmd)
		}
		if want == "any" {
			return
		}
		if got := jsonTypeOf(v); got != want {
			fail("path %s is %s, the golden file says %s", path, got, want)
		}
		switch v := v.(type) {
		case map[string]any:
			_, anyKeys := known[path+"{}"]
			for k, sub := range v {
				if anyKeys {
					walk(path+"{}", sub)
				} else {
					walk(path+"."+k, sub)
				}
			}
		case []any:
			for _, sub := range v {
				walk(path+"[]", sub)
			}
		}
	}
	for k, v := range doc {
		walk("."+k, v)
	}
}

func jsonTypeOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "bool"
	case json.Number:
		return "number"
	default:
		return "unknown"
	}
}

// readGolden reads internal/cli/testdata/document.golden (TestDocumentShape): per
// section, path → JSON type.
func readGolden(t *testing.T) map[string]map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "internal", "cli", "testdata", "document.golden"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	var section map[string]string
	for line := range strings.SplitSeq(string(data), "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = map[string]string{}
			out[strings.Trim(line, "[]")] = section
		default:
			path, typ, _ := strings.Cut(line, " ")
			typ, _, _ = strings.Cut(typ, ",")
			section[path] = typ
		}
	}

	return out
}

// covered requires every command of the golden file to be listed in commands and run
// with success and bad usage, and the outcomes of the table to be checked.
func (r *commandRun) covered() {
	r.t.Helper()
	for cmd := range r.golden {
		if cmd == "document" {
			continue
		}
		if _, ok := commands[cmd]; !ok {
			r.t.Errorf("command %q is not in the table of TestCommands", cmd)
		}
		for _, o := range []string{success, usage} {
			if !r.seen[cmd][o] {
				r.t.Errorf("command %q is not run with outcome %s", cmd, o)
			}
		}
	}
}
