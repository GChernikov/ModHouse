//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"

	"github.com/gchernikov/modhouse/internal/chtest"
)

var update = flag.Bool("update", false, "rewrite the expected output in testdata/*.txtar")

// scriptJobs bounds the scripts that run at the same time: each has databases of its
// own, and a cluster under load times out (CLAUDE.md).
const scriptJobs = 2

// TestScripts runs testdata/*.txtar: the commands of the modhouse binary on a real
// ClickHouse, the files of the project and the expected output in one file (testscript;
// docs/ROADMAP.md, T). The commands besides the standard ones:
//
//	db NAME             the current database from now on ($E2E_DSN, $E2E_DB,
//	                    $E2E_HTTP_URL), created by its first db; $NAME_DSN keeps its DSN
//	modhouse ARGS...    the binary on the current database, the names of the databases
//	                    replaced by <NAME> in its output
//	code N              the exit code of the last modhouse
//	sql QUERY           a query of one column on the current database, a line per row
//	                    on stdout
//	shop DIR            testdata/shop with the placeholders of chtest filled
//
// Condition [cluster] is the topology (and [topology:NAME], NAME single, cluster or
// replicated); [default_config] a server with the configuration of the defaults (not
// odd or eager of docker/). Files of the script get the placeholders of
// chtest.Env.SQL (@on, @cluster, @replicated(NAME)).
func TestScripts(t *testing.T) {
	p := scriptParams(t, chtest.LoadEnv(t))
	p.Dir = "testdata"
	p.UpdateScripts = *update
	testscript.Run(t, p)
}

// scriptParams are the parameters of testscript shared by TestScripts and
// TestRuleExamples: the setup, the conditions and the commands of TestScripts.
func scriptParams(t *testing.T, env chtest.Env) testscript.Params {
	t.Helper()
	bin := binary(t)
	admin := chtest.Open(t, env)
	slots := make(chan struct{}, scriptJobs)
	var mu sync.Mutex
	states := map[*testscript.TestScript]*scriptState{}
	state := func(ts *testscript.TestScript) *scriptState {
		mu.Lock()
		defer mu.Unlock()
		s := states[ts]
		if s == nil {
			s = &scriptState{dbs: map[string]chtest.Env{}}
			states[ts] = s
			ts.Defer(func() {
				for _, drop := range s.drops {
					if err := drop(); err != nil {
						ts.Logf("%v", err)
					}
				}
				for _, db := range s.conns {
					_ = db.Close()
				}
				mu.Lock()
				delete(states, ts)
				mu.Unlock()
			})
		}

		return s
	}

	return testscript.Params{
		RequireUniqueNames: true,
		ContinueOnError:    true,
		Setup: func(e *testscript.Env) error {
			slots <- struct{}{}
			e.Defer(func() { <-slots })
			for _, kv := range []string{"GOCOVERDIR", "PATH"} {
				if v, ok := os.LookupEnv(kv); ok {
					e.Setenv(kv, v)
				}
			}
			for _, kv := range [][2]string{
				{"GIT_AUTHOR_NAME", "e2e"},
				{"GIT_AUTHOR_EMAIL", "e2e@example.com"},
				{"GIT_COMMITTER_NAME", "e2e"},
				{"GIT_COMMITTER_EMAIL", "e2e@example.com"},
				{"E2E_TOPIC_PREFIX", "dev."},
			} {
				e.Setenv(kv[0], kv[1])
			}

			return fillPlaceholders(env, e.WorkDir)
		},
		Condition: func(cond string) (bool, error) {
			if cond == "cluster" {
				return env.IsCluster(), nil
			}
			if topology, ok := strings.CutPrefix(cond, "topology:"); ok {
				return env.Topology == topology, nil
			}
			if cond == "default_config" {
				return env.ServerConfig == "", nil
			}

			return false, errors.New("unknown condition " + cond)
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"db": func(ts *testscript.TestScript, neg bool, args []string) {
				if neg || len(args) != 1 {
					ts.Fatalf("usage: db NAME")
				}
				s := state(ts)
				if e, ok := s.dbs[args[0]]; ok {
					s.current = args[0]
					ts.Setenv("E2E_DSN", e.DSN)
					ts.Setenv("E2E_DB", e.Database())

					return
				}
				var b [4]byte
				_, _ = rand.Read(b[:])
				name := "test_" + hex.EncodeToString(b[:])
				dbEnv, drop, err := chtest.CreateDatabase(context.Background(), admin, env, name)
				ts.Check(err)
				s.drops = append(s.drops, drop)
				s.dbs[args[0]] = dbEnv
				s.current = args[0]
				ts.Setenv(strings.ToUpper(args[0])+"_DSN", dbEnv.DSN)
				ts.Setenv("E2E_DSN", dbEnv.DSN)
				ts.Setenv("E2E_DB", name)
				ts.Setenv("E2E_HTTP_URL", env.HTTPURL)
			},
			"modhouse": func(ts *testscript.TestScript, neg bool, args []string) {
				s := state(ts)
				cmd := exec.CommandContext(context.Background(), bin, args...)
				cmd.Dir = ts.MkAbs(".")
				for _, kv := range []string{
					"PATH", "HOME", "GOCOVERDIR", "E2E_DSN", "E2E_DB", "E2E_HTTP_URL", "E2E_TOPIC_PREFIX",
					"MODHOUSE_DSN",
				} {
					cmd.Env = append(cmd.Env, kv+"="+ts.Getenv(kv))
				}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				code := 0
				var exit *exec.ExitError
				switch {
				case errors.As(err, &exit):
					code = exit.ExitCode()
				case err != nil:
					ts.Fatalf("%v", err)
				}
				s.code = code
				_, _ = ts.Stdout().Write([]byte(s.placeholders(stdout.String())))
				_, _ = ts.Stderr().Write([]byte(s.placeholders(stderr.String())))
				if (code != 0) != neg {
					ts.Fatalf("modhouse %s: exit %d", strings.Join(args, " "), code)
				}
			},
			"code": func(ts *testscript.TestScript, neg bool, args []string) {
				if neg || len(args) != 1 {
					ts.Fatalf("usage: code N")
				}
				if got := strconv.Itoa(state(ts).code); got != args[0] {
					ts.Fatalf("exit code %s, want %s", got, args[0])
				}
			},
			"sql": func(ts *testscript.TestScript, neg bool, args []string) {
				if neg || len(args) != 1 {
					ts.Fatalf("usage: sql QUERY")
				}
				out, err := state(ts).query(env, env.SQL(args[0]))
				ts.Check(err)
				_, _ = ts.Stdout().Write([]byte(out))
			},
			// baseline MODULE puts the module at its baseline for adopt: its migrations moved
			// aside, the migration of its schema.lock left out; ! baseline MODULE restores them.
			"baseline": func(ts *testscript.TestScript, neg bool, args []string) {
				if len(args) != 1 {
					ts.Fatalf("usage: [!] baseline MODULE")
				}
				dir := ts.MkAbs(filepath.Join("modules", args[0]))
				lock, migrations := filepath.Join(dir, "schema.lock"), filepath.Join(dir, "migrations")
				if neg {
					ts.Check(os.Rename(migrations+".off", migrations))
					ts.Check(os.Rename(lock+".off", lock))

					return
				}
				data, err := os.ReadFile(lock)
				ts.Check(err)
				ts.Check(os.Rename(migrations, migrations+".off"))
				ts.Check(os.Rename(lock, lock+".off"))
				data = regexp.MustCompile(`(?m)^migration: \d+\n`).ReplaceAll(data, nil)
				ts.Check(os.WriteFile(lock, data, 0o600))
			},
			"shop": func(ts *testscript.TestScript, neg bool, args []string) {
				if neg || len(args) != 1 {
					ts.Fatalf("usage: shop DIR")
				}
				dir := ts.MkAbs(args[0])
				for path, content := range env.Files(t, filepath.Join("..", "testdata", "shop")) {
					full := filepath.Join(dir, filepath.FromSlash(path))
					ts.Check(os.MkdirAll(filepath.Dir(full), 0o750))
					ts.Check(os.WriteFile(full, []byte(content), 0o600))
				}
			},
		},
	}
}

// scriptState is what the commands of one script share.
type scriptState struct {
	dbs     map[string]chtest.Env
	current string
	conns   map[string]*sql.DB
	drops   []func() error
	code    int
}

// runID matches the run id of a JSON document and of a lock owner; runText the run of
// a failed statement and of a failed event of status in the text output.
var (
	runID   = regexp.MustCompile(`"run_id": "[^"]*"`)
	runText = regexp.MustCompile(`\b(run:? )[0-9a-f]{12}\b`)
)

// placeholders replaces what changes from run to run in the output of modhouse.
func (s *scriptState) placeholders(out string) string {
	for name, e := range s.dbs {
		out = strings.ReplaceAll(out, e.Database(), "<"+name+">")
	}

	out = runText.ReplaceAllString(out, "${1}<run_id>")

	return runID.ReplaceAllString(out, `"run_id": "<run_id>"`)
}

// query runs q, a query of one column, on the current database and returns a line per
// row.
func (s *scriptState) query(env chtest.Env, q string) (string, error) {
	e, ok := s.dbs[s.current]
	if !ok {
		return "", errors.New("no database: run db NAME first")
	}
	if s.conns == nil {
		s.conns = map[string]*sql.DB{}
	}
	db := s.conns[s.current]
	if db == nil {
		var err error
		if db, err = chtest.Opener(env)(context.Background(), e.Database()); err != nil {
			return "", err
		}
		s.conns[s.current] = db
	}
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(q)), "SELECT") {
		// Exec: a query is resent by database/sql after driver.ErrBadConn.
		_, err := db.ExecContext(context.Background(), q)

		return "", err
	}
	rows, err := db.QueryContext(context.Background(), q)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var v any
		if err := rows.Scan(&v); err != nil {
			return "", err
		}
		fmt.Fprintln(&b, v)
	}

	return b.String(), rows.Err()
}

// fillPlaceholders fills the placeholders of chtest.Env.SQL in the files of a script.
func fillPlaceholders(env chtest.Env, dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if filled := env.SQL(string(data)); filled != string(data) {
			return os.WriteFile(path, []byte(filled), 0o600)
		}

		return nil
	})
}
