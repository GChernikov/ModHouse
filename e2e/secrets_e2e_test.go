//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// secret is the marker value of the secrets of TestSecrets: a password and a variable.
const secret = "Zq7SecretMarker"

// TestSecrets: a secret given to modhouse, the password of the connection or the value
// of a variable, appears in nothing modhouse writes: stdout and stderr in both formats
// and at debug level, the JSON report, the files it writes and its state tables, on
// success and on every failure path (docs/spec/MODULE_FORMAT.md, "SQL file processing";
// docs/spec/CONFIG.md, connection). The server itself keeps the statements it ran
// (system.query_log): out of reach of modhouse, docs/guides/MIGRATION_PLAYBOOK.md, "Keep
// secrets out of SQL".
func TestSecrets(t *testing.T) {
	r := newCommandRun(t)
	r.extraEnv = []string{"SECRETS_VALUE=" + secret}
	r.write("modhouse.yaml", r.read("modhouse.yaml")+"vars:\n  SECRET: \"${SECRETS_VALUE}\"\n")
	a := r.env.DSN
	scan := func(what string, data []byte) {
		t.Helper()
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("the secret is in %s:\n%s", what, data)
		}
	}
	// runs executes args in both formats at debug level and requires the code of the error
	// ("" for success) of the JSON document.
	runs := func(code, dsn string, args ...string) []byte {
		t.Helper()
		var out []byte
		report := filepath.Join(t.TempDir(), "report.json")
		for _, format := range [][]string{
			{"--format", "json", "--log-format", "json", "--report", "json=" + report},
			{"--format", "text"},
		} {
			res := r.run(dsn, append(append([]string{"--log-level", "debug"}, args...), format...)...)
			scan(strings.Join(args, " ")+" stdout", res.stdout)
			scan(strings.Join(args, " ")+" stderr", res.stderr)
			if format[1] != "json" {
				continue
			}
			out = res.stdout
			var doc struct {
				Error *struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			got := ""
			if err := json.Unmarshal(res.stdout, &doc); err == nil && doc.Error != nil {
				got = doc.Error.Code
			}
			if got != code {
				t.Fatalf("%v: code %q, want %q\n%s\n%s", args, got, code, res.stdout, res.stderr)
			}
		}
		data, _ := os.ReadFile(report)
		scan(strings.Join(args, " ")+" report", data)

		return out
	}

	// The password of the connection: refused by the server, a server out of reach, a
	// DSN that is no URL, a DSN of HTTP, the password key of the config.
	u, err := url.Parse(a)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(u.User.Username(), secret)
	refusedDSN := u.String()
	u.Host = "127.0.0.1:1"
	downWithSecret := u.String() + "&dial_timeout=1s"
	if !strings.Contains(u.String(), "?") {
		downWithSecret = u.String() + "?dial_timeout=1s"
	}
	for dsn, code := range map[string]string{
		refusedDSN: "config_invalid", downWithSecret: "database_unavailable",
		"default:" + secret + "@localhost:9000":           "config_invalid",
		"http://default:" + secret + "@localhost:8123/db": "config_invalid",
	} {
		for _, cmd := range []string{"install", "status", "check"} {
			runs(code, dsn, r.args(cmd, dsn)...)
		}
	}
	server, err := url.Parse(a)
	if err != nil {
		t.Fatal(err)
	}
	r.write("password.yaml", "connection:\n  dsn: 'clickhouse://default@"+server.Host+"/"+r.env.Database()+
		"'\n  password: "+secret+"\n  dial_timeout: 1s\nmodules_dir: modules\n")
	runs("config_invalid", a, "--config", "password.yaml", "install")

	// A variable: in a dictionary (the server shows its password as [HIDDEN]) and in
	// statements that run and fail.
	// The source of the dictionary is a user whose password is the secret.
	admin := chtest.Open(t, r.env)
	user := "secrets_" + r.env.Database()
	r.exec(admin, r.env.SQL("CREATE USER IF NOT EXISTS "+user+" @on IDENTIFIED BY '"+secret+"'"))
	t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), r.env.SQL("DROP USER IF EXISTS "+user+" @on")) })
	r.exec(admin, r.env.SQL("GRANT @on SELECT ON *.* TO "+user))
	dict := "CREATE DICTIONARY IF NOT EXISTS t_dict @on (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" +
		"QUERY 'SELECT toUInt64(1) AS id' USER '" + user + "' PASSWORD '${SECRET}')) LIFETIME(0) LAYOUT(FLAT());\n"
	r.write("modules/core/migrations/20260102000000_s.sql", dict+"SELECT '${SECRET}';\n"+
		"-- +modhouse down\nSELECT throwIf(1, 'down of ${SECRET}');\n")
	runs("", a, r.args("schema refresh", a)...)
	r.git("add", ".")
	r.git("commit", "-q", "-m", "secret")
	r.git("tag", "-f", "base")
	for _, args := range [][]string{
		{"lint"},
		{"plan"},
		{"install", "--dry-run"},
		{"install"},
		{"status"},
		{"verify"},
		{"test"},
		r.args("schema dump", a), r.args("check consistency", a), r.args("check", a),
		{"rollback", "--dry-run"},
	} {
		runs("", a, args...)
	}
	// Its Down fails with the value in the message of the server: replaced.
	if out := runs("sql_failed", a, "rollback"); !bytes.Contains(out, []byte("down of ${SECRET}")) {
		t.Fatalf("the error does not show the placeholder:\n%s", out)
	}
	// schema render writes the secret into its file, and only there.
	fresh, _ := chtest.NewDatabase(t, r.env)
	runs("", fresh.DSN, r.args("schema render", fresh.DSN)...)
	rendered := filepath.Join(r.dir, "render.sql")
	info, err := os.Stat(rendered)
	if err != nil || info.Mode().Perm() != 0o600 || !strings.Contains(r.read("render.sql"), secret) {
		t.Errorf("the rendered file: %v %v", info, err)
	}
	r.remove("render.sql")
	res := r.run(fresh.DSN, append([]string{"--log-level", "debug", "--format", "json"},
		r.args("schema install", fresh.DSN)...)...)
	if scan("schema install", append(res.stdout, res.stderr...)); res.exit != 0 {
		t.Fatalf("schema install: %s", res.stderr)
	}
	runs("target_not_empty", fresh.DSN, r.args("schema install", fresh.DSN)...)
	b, _ := chtest.NewDatabase(t, r.env)
	runs("databases_differ", a, "diff", "--source", a, "--target", b.DSN)
	r.write("modules/core/migrations/20260103000000_bad.sql", "SELECT throwIf(1, 'up of ${SECRET}');\n")
	runs("sql_failed", a, "install")
	runs("sql_failed", a, r.args("check consistency", a)...) // in a scratch database

	// The control: the secret reached the server, and the scan sees it where it is shown.
	if res := r.run(a, "install", "--dry-run", "--show-values"); !bytes.Contains(res.stdout, []byte(secret)) {
		t.Fatalf("--show-values does not show the secret:\n%s", res.stdout)
	}

	// The files modhouse wrote and its state tables.
	err = filepath.WalkDir(r.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(path, string(filepath.Separator)+".git"+
			string(filepath.Separator)) {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if filepath.Base(path) != "modhouse.yaml" && filepath.Base(path) != "password.yaml" {
			scan(path, data)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	db := chtest.Open(t, r.env)
	for _, table := range chtest.Strings(t, db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND name LIKE 'modhouse%'") {
		rows := chtest.Strings(t, db, "SELECT toString(tuple(*)) FROM `"+table+"`")
		scan("table "+table, []byte(strings.Join(rows, "\n")))
	}
}
