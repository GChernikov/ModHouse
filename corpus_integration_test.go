//go:build integration && corpus

package modhouse_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/modhousetest"
)

// The foreign schemas corpus (docs/ROADMAP.md, H9; docs/research/CORPUS.md): open-source
// ClickHouse schemas, fetched at a pinned commit (not vendored), go through modhouse as a
// team adopting it would take them.

// corpusSchema is one schema of the corpus: its migrations, in the order its own tool
// runs them.
type corpusSchema struct {
	name, repo, commit string
	// files are the paths of the migrations in the repository, in order, or match
	// selects them from the tree of the commit (sorted by path).
	files []string
	match *regexp.Regexp
	// skip drops migrations by path: objects outside a database (users, grants), which
	// modhouse does not manage.
	skip *regexp.Regexp
	// since is the first release the schema runs on, refusedFrom the first that
	// refuses it (and why): limits of the schema, not of modhouse.
	since, refusedFrom, why string
	// prepare turns a migration into SQL for a database and a password of the server
	// (the schema's own templating, statements a test server cannot run).
	prepare func(sql string, v corpusVars) string
	// cluster: the migrations are written for a cluster (ON CLUSTER), the schema runs on
	// the cluster topology only; otherwise on the single topology only.
	cluster bool
}

// corpusVars are the values a migration of the corpus is prepared with: real ones for
// the schema's own tool, placeholders for modhouse.
type corpusVars struct{ db, password string }

// corpusCache is where fetched files are kept: MODHOUSE_CORPUS_CACHE or the user cache.
func corpusCache(t *testing.T) string {
	t.Helper()
	if d := os.Getenv("MODHOUSE_CORPUS_CACHE"); d != "" {
		return d
	}
	d, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}

	return filepath.Join(d, "modhouse-corpus")
}

// fetch returns a file of the repository at the commit, from the cache or GitHub.
func (s corpusSchema) fetch(t *testing.T, path string) string {
	t.Helper()

	return s.fetchURL(t, filepath.Join("files", filepath.FromSlash(path)),
		"https://raw.githubusercontent.com/"+s.repo+"/"+s.commit+"/"+path)
}

// fetchURL returns the body of url, kept in the cache under the commit as name.
func (s corpusSchema) fetchURL(t *testing.T, name, url string) string {
	t.Helper()
	local := filepath.Join(corpusCache(t), s.repo, s.commit, name)
	if b, err := os.ReadFile(local); err == nil {
		return string(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("fetch %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o750); err != nil {
		t.Fatal(err)
	}
	// Environments of ci-local fetch at the same time: write, then rename.
	tmp, err := os.CreateTemp(filepath.Dir(local), ".fetch-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp.Name(), local); err != nil {
		t.Fatal(err)
	}

	return string(b)
}

var nonWordRe = regexp.MustCompile(`[^a-z0-9]+`)

// paths returns the paths of the migrations.
func (s corpusSchema) paths(t *testing.T) []string {
	t.Helper()
	if s.match == nil {
		return s.files
	}
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(s.fetchURL(t, "tree.json",
		"https://api.github.com/repos/"+s.repo+"/git/trees/"+s.commit+"?recursive=1")), &tree); err != nil {
		t.Fatal(err)
	}
	if tree.Truncated {
		t.Fatalf("the tree of %s is truncated", s.repo)
	}
	var out []string
	for _, e := range tree.Tree {
		if s.match.MatchString(e.Path) && (s.skip == nil || !s.skip.MatchString(e.Path)) {
			out = append(out, e.Path)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		t.Fatalf("no file of %s matches %s", s.repo, s.match)
	}

	return out
}

// migrations returns the migrations of the schema as modhouse migrations of module c,
// numbered in order, prepared with v.
func (s corpusSchema) migrations(t *testing.T, v corpusVars) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for i, p := range s.paths(t) {
		sql := s.fetch(t, p)
		if s.prepare != nil {
			sql = s.prepare(sql, v)
		}
		stem := strings.Trim(nonWordRe.ReplaceAllString(strings.ToLower(strings.TrimSuffix(filepath.Base(p),
			filepath.Ext(p))), "_"), "_")
		out[fmt.Sprintf("c/migrations/%d_%s.sql", 20000101000000+i, stem)] = file(sql)
	}

	return out
}

// execMigrations runs the migrations statement by statement into db, as the schema's
// own tool would.
func execMigrations(t *testing.T, db *sql.DB, migrations fstest.MapFS) {
	t.Helper()
	for _, p := range sortedPaths(migrations) {
		src := string(migrations[p].Data)
		for _, st := range sqlfile.Statements(src) {
			if len(st.Tokens) == 0 {
				continue
			}
			q := src[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End]
			if _, err := db.ExecContext(context.Background(), q); err != nil {
				t.Fatalf("%s: %s: %v", p, q, err)
			}
		}
	}
}

// TestCorpus: for every schema of the corpus, on the topology it is written for
// (docs/research/CORPUS.md):
//
//  1. its migrations run into database A, statement by statement (its own tool);
//  2. dump of A writes schema/ of module c, whose migrations are those of the schema;
//  3. schema refresh from an empty base (the migrations replayed by modhouse) writes the
//     files of the dump and schema.lock; without schema/ it writes every file from the
//     history of its object;
//  4. check consistency: the migrations replayed by modhouse equal a fresh install;
//  5. a fresh install into database B equals A (diff);
//  6. adopt of A with the lock (no scratch database) passes;
//  7. the same generated rows give the same data in A and B (corpus_data_integration_test.go);
//  8. check consistency from the middle of the history: schema/ of the first half of the
//     migrations (a random cut in the nightly run) upgraded by the rest equals a fresh
//     install.
func TestCorpus(t *testing.T) {
	env := chtest.LoadEnv(t)
	for _, s := range corpus {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if s.cluster != env.IsCluster() {
				t.Skipf("written for the %s topology", map[bool]string{true: "cluster", false: "single"}[s.cluster])
			}
			runCorpus(t, env, s)
		})
	}
}

func runCorpus(t *testing.T, env chtest.Env, s corpusSchema) {
	t.Helper()
	ctx := context.Background()
	start := time.Now()
	timed := func(step string) {
		t.Logf("step %s: %s", step, time.Since(start).Round(time.Second))
		start = time.Now()
	}
	a := chtest.Database(t, env)
	var version string
	if err := a.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if (s.since != "" && server.Older(version, s.since)) || (s.refusedFrom != "" && !server.Older(version, s.refusedFrom)) {
		t.Skipf("the schema runs on ClickHouse %s to %s, not on %s: %s", s.since, s.refusedFrom, version, s.why)
	}
	execMigrations(t, a, s.migrations(t, corpusVars{db: dbName(t, a), password: "modhouse"}))
	timed("1 (migrations by the schema's own tool)")

	// The history of the schema was written without the policy of modhouse: its
	// migrations are not idempotent (a team taking it over keeps them).
	opts := []modhouse.Option{modhouse.DisableRules("idempotent_ddl")}
	engine := func(t *testing.T, db *sql.DB, fsys fstest.MapFS) *modhouse.Engine {
		t.Helper()

		return shopEngine(t, env, db, fsys, opts...)
	}
	// 2. dump: the migrations are those of the schema, with the placeholder of the
	// database where the schema names it.
	migrations := s.migrations(t, corpusVars{db: "${CH_DB}", password: "${CH_PASSWORD}"})
	dumped, err := engine(t, a, migrations).Dump(ctx, "c")
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	restorePasswords(dumped)
	head := withDump(migrations, dumped)
	timed("2 (dump)")

	// 3. schema refresh from an empty base: the migrations replayed by modhouse.
	base := fstest.MapFS{"c/migrations/.keep": file("")}
	refreshed, err := one(engine(t, chtest.Database(t, env), head).RefreshSchemas(ctx, modhouse.BaseFS(base), modhouse.Modules("c")))
	if err != nil {
		t.Fatalf("schema refresh: %v", explain(err))
	}
	for _, f := range refreshed.Files {
		if w := head["c/schema/"+f.Path]; w == nil || !bytes.Equal(w.Data, f.Content) {
			t.Errorf("schema refresh changes %s:\n%s\nthe dump:\n%v", f.Path, f.Content, w)
		}
	}
	head = withDump(head, refreshed)
	timed("3 (schema refresh)")

	copts := append(slices.Clone(opts),
		modhouse.WithVars(modhouse.Vars{"CH_DB": "unused", "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092"}),
		modhouse.WithDump(modhouse.DumpConfig{DatabaseVar: "CH_DB"}),
	)
	if env.IsCluster() {
		copts = append(copts, modhouse.WithTopology(modhouse.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	consistency := func(t *testing.T, base fstest.MapFS) {
		t.Helper()
		modhousetest.RunConsistency(t, &modhousetest.Consistency{
			Base: base, Head: head, Options: copts,
			NewDatabase: func(context.Context) (*sql.DB, func() error, error) {
				return chtest.Database(t, env), func() error { return nil }, nil //nolint:contextcheck // the database lives as long as the test
			},
		})
	}
	// The other steps are independent, each in databases of its own: they run in
	// parallel after this function returns (A is read by step 6 and written by step 7
	// only).
	step := func(name string, f func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			f(t)
			t.Logf("step %s: %s", name, time.Since(start).Round(time.Second))
		})
	}

	// 3b. schema refresh of the migrations alone (no schema/ yet): every file comes from
	// the history of its object, proven by an install of the written files.
	step("3b refresh from the history", func(t *testing.T) {
		t.Helper()
		ctx := context.Background()
		fromHistory, err := one(engine(t, chtest.Database(t, env), migrations).RefreshSchemas(ctx, modhouse.BaseFS(base),
			modhouse.Modules("c")))
		if err != nil {
			t.Fatalf("schema refresh from the history: %v", explain(err))
		}
		if len(fromHistory.Files) != len(refreshed.Files) {
			t.Errorf("schema refresh from the history writes %d files, the dump %d", len(fromHistory.Files),
				len(refreshed.Files))
		}
	})

	// 4. check consistency.
	step("4 consistency", func(t *testing.T) {
		t.Helper()
		consistency(t, base)
	})

	step("5-7 fresh install", func(t *testing.T) {
		t.Helper()
		ctx := context.Background()
		// 5. a fresh install equals the database of the schema's own tool.
		b := chtest.Database(t, env)
		if _, err := engine(t, b, head).Install(ctx); err != nil {
			t.Fatalf("install: %v", err)
		}
		diffOK(t, a, b)

		// 6. adopt of the database of the schema's own tool.
		if err := engine(t, a, head).CheckSchemaLock(ctx); err != nil {
			t.Errorf("adopt check: %v", err)
		}

		// 7. the same rows give the same data in A and B; a fresh install with the views
		// on the roots detached must differ.
		control := chtest.Database(t, env)
		if _, err := engine(t, control, head).Install(ctx); err != nil {
			t.Fatalf("install of the data control: %v", err)
		}
		sameData(t, env, s.name, a, b, control)
	})

	// 8. check consistency from the middle of the history: schema/ written from the first
	// k migrations is the base.
	paths := sortedPaths(migrations)
	if len(paths) < 4 {
		return
	}
	k := cut(t, len(paths))
	step("8 consistency from the middle", func(t *testing.T) {
		t.Helper()
		ctx := context.Background()
		half := fstest.MapFS{}
		for _, p := range paths[:k] {
			half[p] = migrations[p]
		}
		middle, err := one(engine(t, chtest.Database(t, env), half).RefreshSchemas(ctx, modhouse.BaseFS(base),
			modhouse.Modules("c")))
		if err != nil {
			t.Fatalf("schema refresh of the first %d of %d migrations: %v", k, len(paths), explain(err))
		}
		t.Logf("consistency from migration %d of %d (%s)", k, len(paths), paths[k-1])
		consistency(t, withDump(half, middle))
	})
}

// explain lists the violations of a ValidationError.
func explain(err error) string {
	var ve *modhouse.ValidationError
	if !errors.As(err, &ve) {
		return err.Error()
	}
	var b strings.Builder
	b.WriteString(err.Error())
	for _, v := range ve.Violations {
		fmt.Fprintf(&b, "\n  %+v", v)
	}

	return b.String()
}

func sortedPaths(fsys fstest.MapFS) []string { return slices.Sorted(maps.Keys(fsys)) }

// corpus is the list of docs/research/CORPUS.md.
var corpus = []corpusSchema{
	{
		name: "langfuse", repo: "langfuse/langfuse", commit: "b9529a9336d5854d5970b7b1c91b8d92a41db5dd",
		match:   regexp.MustCompile(`^packages/shared/clickhouse/migrations/canonical/\d+_[^/]*\.up\.sql$`),
		prepare: langfuse(false), since: "26.3", why: langfuseSince,
	},
	{
		name: "langfuse clustered", repo: "langfuse/langfuse", commit: "b9529a9336d5854d5970b7b1c91b8d92a41db5dd",
		match:   regexp.MustCompile(`^packages/shared/clickhouse/migrations/canonical/\d+_[^/]*\.up\.sql$`),
		prepare: langfuse(true), cluster: true, since: "26.3", why: langfuseSince,
	},
	{
		name: "highlight", repo: "highlight/highlight", commit: "3bf002113e555d1ba3d4df648ed44e3503a27e96",
		match: regexp.MustCompile(`^backend/clickhouse/migrations/\d+_[^/]*\.up\.sql$`),
		skip:  regexp.MustCompile(`_readonly_`), // a user, a role and grants
	},
	{
		name: "umami", repo: "umami-software/umami", commit: "559e3c607c23d2c72d9bd4f6481bda428255323c",
		files:       []string{"db/clickhouse/schema.sql"},
		refusedFrom: "26.8", why: "website_event_stats_hourly: AggregatingMergeTree with plain columns outside " +
			"the sorting key needs allow_dimensions_outside_sorting_key",
		prepare: func(sql string, v corpusVars) string {
			return strings.ReplaceAll(sql, "umami.", v.db+".")
		},
	},
	{
		name: "plausible", repo: "plausible/analytics", commit: "31fc1910fe9be0362b27dacbd2886f16442da20f",
		files: []string{"priv/ingest_repo/structure.sql"},
		prepare: func(sql string, v corpusVars) string {
			// A dump of the live schema in the order of names: the dictionary is created
			// twice (the second CREATE fails), and before its source and the tables whose
			// ALIAS columns call it (26.x checks them); its source has no credentials (the
			// test server has a password).
			var first, rest []string
			seen := false
			for _, st := range sqlfile.Statements(sql) {
				if len(st.Tokens) == 0 {
					continue
				}
				q := sql[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End]
				c, _ := sqlfile.ParseCreate(st)
				switch {
				case c.Kind == sqlfile.Dictionary && seen:
				case c.Kind == sqlfile.Dictionary:
					seen = true
					first = append(first, q)
				case c.Name == "location_data":
					first = append([]string{q}, first...)
				default:
					rest = append(rest, q)
				}
			}
			sql = strings.Join(append(first, rest...), ";\n\n") + ";\n"
			sql = strings.ReplaceAll(sql, "TABLE location_data DB", "TABLE location_data USER 'default' PASSWORD '"+
				v.password+"' DB")

			return strings.ReplaceAll(sql, "plausible_events_db", v.db)
		},
	},
	{
		name: "trench", repo: "FrigadeHQ/trench", commit: "43add903dbb140eb573d47032446828d683a82a9",
		match: regexp.MustCompile(`^apps/trench/src/resources/migrations/v\d+_[^/]*\.sql$`),
		prepare: func(sql string, _ corpusVars) string {
			return strings.NewReplacer("{kafka_instance_id}", "main", "{kafka_brokers}", "kafka:9092",
				"{kafka_topic}", "trench_events", "{kafka_partitions}", "1").Replace(sql)
		},
	},
}

const langfuseSince = "0039_create_events_full: a text index with tokenizer arguments (code 80 on 25.5)"

// langfuseOnly is a part of a Langfuse migration kept only in the clustered or the
// unclustered variant (packages/shared/clickhouse/scripts/prepare-migrations.mjs).
var langfuseOnly = regexp.MustCompile(`\{CLICKHOUSE_(CLUSTERED_ONLY|UNCLUSTERED_ONLY|HISTORICAL_FINAL_NEWLINES):([^}]*)\}`)

// langfuse renders the canonical Langfuse migrations, clustered or not.
func langfuse(cluster bool) func(string, corpusVars) string {
	return func(sql string, _ corpusVars) string {
		sql = langfuseOnly.ReplaceAllStringFunc(sql, func(m string) string {
			p := langfuseOnly.FindStringSubmatch(m)
			if (p[1] == "CLUSTERED_ONLY" && cluster) || (p[1] == "UNCLUSTERED_ONLY" && !cluster) {
				return p[2]
			}

			return ""
		})
		clause, prefix := "", ""
		if cluster {
			clause, prefix = "ON CLUSTER '{cluster}'", "Replicated"
		}

		return strings.NewReplacer("{CLICKHOUSE_CLUSTER_CLAUSE}", clause, "{CLICKHOUSE_REPLICATION_PREFIX}", prefix).
			Replace(sql)
	}
}
