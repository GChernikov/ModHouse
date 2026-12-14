//go:build integration && corpus

package engine_test

import (
	"bytes"
	"cmp"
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
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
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
	// byNumber orders the matched files by the number their name starts with
	// (clickhouse-migrations: 1_a.sql, 2_b.sql, …, 10_c.sql), not by path.
	byNumber bool
	// skip drops migrations by path: objects outside a database (users, grants), which
	// modhouse does not manage.
	skip *regexp.Regexp
	// since is the first release the schema runs on, refusedFrom the first that
	// refuses it (and why): limits of the schema, not of modhouse.
	since, refusedFrom, why string
	// checkpoints are installable prefixes of this pinned history for the nightly cut.
	checkpoints  []int
	rejectedCuts []corpusRejectedCut
	// prepare turns a migration into SQL for a database and a password of the server
	// (the schema's own templating, statements a test server cannot run).
	prepare func(sql string, v corpusVars) string
	// topology the migrations are written for, the only one the schema runs on: ""
	// (single), cluster (ON CLUSTER) or replicated (a database with engine Replicated).
	topology string
	// raw is the address of the files of the repository, to which the commit and the
	// path are appended; "" is GitHub.
	raw string
	// module is the module.yaml of the team taking the schema over (e.g. an opaque
	// object), "" for none.
	module string
	// after appends statements to a migration, by file name, before prepare: what the
	// team taking the schema over writes where its application creates objects outside
	// the migrations, or where the history forgot a drop.
	after map[string]func(corpusVars) string
}

// corpusRejectedCut is a prefix that the source schema cannot reproduce from a
// snapshot on the given ClickHouse release ("" for every release).
type corpusRejectedCut struct {
	release string
	count   int
	object  string
	reason  string
}

// on reports whether the cut is rejected on the release of version.
func (c corpusRejectedCut) on(version string) bool {
	return c.release == "" || strings.HasPrefix(version, c.release+".")
}

// corpusVars are the values a migration of the corpus is prepared with: real ones for
// the schema's own tool, placeholders for modhouse.
type corpusVars struct{ db, password string }

// modhouse reports whether the values are the placeholders of modhouse.
func (v corpusVars) modhouse() bool { return strings.HasPrefix(v.db, "${") }

// withoutFunctions returns the statements of sql but CREATE FUNCTION, joined by ";".
func withoutFunctions(sql string) string {
	var out []string
	for _, st := range sqlfile.Statements(sql) {
		if !sqlfile.IsCreateFunction(st) && len(st.Tokens) > 0 {
			out = append(out, sql[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End])
		}
	}

	return strings.Join(out, ";\n\n") + ";\n"
}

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

	raw := cmp.Or(s.raw, "https://raw.githubusercontent.com/"+s.repo+"/")

	return s.fetchURL(t, filepath.Join("files", filepath.FromSlash(path)), raw+s.commit+"/"+path)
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
	if s.byNumber {
		slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(leadingNumber(a), leadingNumber(b)) })
	}
	if len(out) == 0 {
		t.Fatalf("no file of %s matches %s", s.repo, s.match)
	}

	return out
}

// leadingNumber is the number the file name of path starts with.
func leadingNumber(path string) int {
	n, _ := strconv.Atoi(leadingDigitsRe.FindString(filepath.Base(path)))

	return n
}

var leadingDigitsRe = regexp.MustCompile(`^\d+`)

// migrations returns the migrations of the schema as modhouse migrations of module c,
// numbered in order, prepared with v.
func (s corpusSchema) migrations(t *testing.T, v corpusVars) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for i, p := range s.paths(t) {
		sql := s.fetch(t, p)
		if add := s.after[filepath.Base(p)]; add != nil {
			sql = strings.TrimRight(sql, "; \n") + ";\n\n" + add(v)
		}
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
//     install;
//  9. lint of the module;
//  10. the catalog alone (corpusSchemaOnly): a portable dump of A, without migrations, gives
//     the objects of A by schema render and by schema install.
//
// Before the schemas, on every topology, the fixtures of step 7 are checked to leave the
// same data whatever the order of the views (fixturesIndependentOfViewOrder).
func TestCorpus(t *testing.T) {
	env := chtest.LoadEnv(t)
	t.Run("fixtures independent of view order", func(t *testing.T) {
		t.Parallel()
		fixturesIndependentOfViewOrder(t, env)
	})
	for _, s := range corpus {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if want := cmp.Or(s.topology, "single"); want != env.Topology {
				t.Skipf("written for the %s topology", want)
			}
			runCorpus(t, env, s)
		})
	}
}

// corpusSchemaOnly compares a with databases made of its portable dump d, in fsys: by the
// rendered file in one session, and by schema install in parallel.
func corpusSchemaOnly(t *testing.T, env chtest.Env, a *sql.DB, fsys fstest.MapFS, d *engine.Dump) {
	t.Helper()
	ctx := context.Background()
	vars := engine.Vars{}
	for _, v := range d.Portable.Variables {
		if vars[v.Name] = v.Value; v.Required {
			vars[v.Name] = "modhouse"
		}
	}
	newEngine := func(db *sql.DB) *engine.Engine {
		own := maps.Clone(vars)
		own["CH_DB"] = dbName(t, db)

		return testEngine(t, env, db, fsys, engine.WithVars(own), engine.WithParallel(4))
	}
	rendered, installed := chtest.Database(t, env), chtest.Database(t, env)
	res, err := newEngine(rendered).Render(ctx, nil, engine.Modules("c"))
	if err != nil {
		t.Fatalf("schema render: %v", err)
	}
	if err := runRendered(t, env, res.SQL); err != nil {
		t.Fatalf("the rendered file: %v", err)
	}
	diffOK(t, a, rendered)
	ins, err := newEngine(installed).InstallSchema(ctx, engine.Modules("c"))
	if err != nil {
		t.Fatalf("schema install: %v", err)
	}
	diffOK(t, a, installed)
	t.Logf("%d objects, %d statements, %d variables", ins.Objects, res.Statements, len(d.Portable.Variables))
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
		t.Skipf("the schema runs on ClickHouse %s to %s, not on %s: %s", cmp.Or(s.since, "any release"),
			cmp.Or(s.refusedFrom, "the latest"), version, s.why)
	}
	execMigrations(t, a, s.migrations(t, corpusVars{db: dbName(t, a), password: "modhouse"}))
	timed("1 (migrations by the schema's own tool)")
	compareCatalogDDL(t, a)
	timed("catalog DDL comparison")

	// The history of the schema was written without the policy of modhouse: its
	// migrations are not idempotent (a team taking it over keeps them).
	opts := []engine.Option{engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled)}
	install := func(t *testing.T, db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		t.Helper()

		return testEngine(t, env, db, fsys, opts...)
	}
	// 2. dump: the migrations are those of the schema, with the placeholder of the
	// database where the schema names it.
	migrations := s.migrations(t, corpusVars{db: "${CH_DB}", password: "${CH_PASSWORD}"})
	if s.module != "" {
		migrations["c/module.yaml"] = file(s.module)
	}
	// The journal of another tool proves nothing to a dump: it is of a module without them.
	noMigrations := fstest.MapFS{"c/module.yaml": file(s.module)}
	dumped, err := install(t, a, noMigrations).Dump(ctx, "c")
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	portable, err := install(t, a, noMigrations).Dump(ctx, "c", engine.Portable())
	if err != nil {
		t.Fatalf("portable dump: %v", err)
	}
	restorePasswords(dumped)
	head := withDump(migrations, dumped)
	timed("2 (dump)")

	// 3. schema refresh from an empty base: the migrations replayed by modhouse write the
	// objects from their statements (the placeholders of the dump that the migrations
	// that a file does not hold are refused: provenance.lost). The same refresh again writes
	// the same schema/ and schema.lock byte for byte (that a refresh from what refresh
	// wrote keeps every file verbatim, every case of TestRefreshParams checks). The proof
	// of each refresh and steps 4-6 check that the files give the schema of A.
	base := fstest.MapFS{"c/migrations/.keep": file("")}
	refresh := func(base, head fstest.MapFS) *engine.Dump {
		t.Helper()
		db := chtest.Database(t, env) //nolint:contextcheck // the database lives as long as the test
		d, err := one(install(t, db, head).RefreshSchemas(ctx, engine.BaseFS(base), engine.Modules("c")))
		if err != nil {
			t.Fatalf("schema refresh: %v", explain(err))
		}

		return d
	}
	refreshed, again := refresh(base, head), refresh(base, head)
	if !bytes.Equal(refreshed.Lock.Marshal(), again.Lock.Marshal()) {
		t.Errorf("the same refresh writes another schema.lock:\n%s\nthen\n%s", refreshed.Lock.Marshal(), again.Lock.Marshal())
	}
	for i, f := range refreshed.Files {
		if i >= len(again.Files) || again.Files[i].Path != f.Path || !bytes.Equal(again.Files[i].Content, f.Content) {
			t.Errorf("the same refresh writes %s otherwise", f.Path)
		}
	}
	head = withDump(head, refreshed)
	timed("3 (schema refresh)")

	copts := append(slices.Clone(opts),
		engine.WithVars(engine.Vars{"CH_DB": "unused", "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092"}),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
	)
	switch {
	case env.IsCluster():
		copts = append(copts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	case env.IsReplicated():
		copts = append(copts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", Replicated: true}))
	}
	consistency := func(t *testing.T, base fstest.MapFS) {
		t.Helper()
		rep, err := (&check.Consistency{
			Base: base, Head: head, Options: copts,
			NewDatabase: func(context.Context) (*sql.DB, func() error, error) {
				return chtest.Database(t, env), func() error { return nil }, nil //nolint:contextcheck // the database lives as long as the test
			},
		}).Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rep.Modules {
			for _, p := range m.Problems() {
				t.Errorf("%s: %s", m.Name, p)
			}
		}
	}
	// 10. the schema without the migrations. Before the parallel steps, not among them: two
	// more databases of a large schema (GitLab: 216 objects on four servers) at the same time
	// take a server out of the memory of the machine.
	t.Run("10 schema only", func(t *testing.T) {
		corpusSchemaOnly(t, env, a, withDump(noMigrations, portable), portable)
	})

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
		fromHistory, err := one(install(t, chtest.Database(t, env), migrations).RefreshSchemas(ctx, engine.BaseFS(base),
			engine.Modules("c")))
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
		if _, err := install(t, b, head).Install(ctx); err != nil {
			t.Fatalf("install: %v", err)
		}
		diffOK(t, a, b)

		// 6. adopt of the database of the schema's own tool.
		if err := install(t, a, head).CheckSchemaLock(ctx); err != nil {
			t.Errorf("adopt check: %v", err)
		}

		// 7. the same rows give the same data in A and B; a fresh install with the views
		// on the roots detached must differ.
		control := chtest.Database(t, env)
		if _, err := install(t, control, head).Install(ctx); err != nil {
			t.Fatalf("install of the data control: %v", err)
		}
		sameData(t, env, s.name, a, b, control)
	})

	// 9. the rules: lint of the head against the empty base, every rule at warning but
	// idempotent_ddl (off for the corpus, above).
	step("9 lint", func(t *testing.T) {
		t.Helper()
		lopts := slices.Clone(copts)
		for _, r := range rules.All() {
			if r.Name() != "idempotent_ddl" {
				lopts = append(lopts, engine.WithRuleLevel(r.Name(), engine.LevelWarning))
			}
		}
		rep, err := testEngine(t, env, a, head, lopts...).Lint(context.Background(), engine.BaseFS(base))
		if err != nil {
			t.Fatalf("lint: %v", err)
		}
		for _, v := range rep.Violations {
			t.Logf("FINDING %s %s:%d: %s", v.Rule, v.Path, v.Line, v.Message)
		}
	})

	// 8. check consistency from the middle of the history: schema/ written from the first
	// k migrations is the base.
	paths := slices.DeleteFunc(sortedPaths(migrations), func(path string) bool {
		return !strings.HasPrefix(path, "c/migrations/")
	})
	if len(paths) < 4 {
		return
	}
	refreshPrefix := func(t *testing.T, k int) (fstest.MapFS, *engine.Dump, error) {
		t.Helper()
		if k < 1 || k >= len(paths) {
			t.Fatalf("invalid migration cut %d of %d", k, len(paths))
		}
		prefix := maps.Clone(migrations)
		for _, path := range paths[k:] {
			delete(prefix, path)
		}
		dump, err := one(install(t, chtest.Database(t, env), prefix).RefreshSchemas(t.Context(),
			engine.BaseFS(base), engine.Modules("c")))

		return prefix, dump, err
	}
	k := s.cut(t, len(paths), version)
	step("8 consistency from the middle", func(t *testing.T) {
		t.Helper()
		prefix, middle, err := refreshPrefix(t, k)
		if err != nil {
			t.Fatalf("schema refresh of the first %d of %d migrations: %v", k, len(paths), explain(err))
		}
		t.Logf("consistency from migration %d of %d (%s)", k, len(paths), paths[k-1])
		consistency(t, withDump(prefix, middle))
	})
	for _, cut := range s.rejectedCuts {
		if !cut.on(version) {
			continue
		}
		step(fmt.Sprintf("8 rejects cut %d", cut.count), func(t *testing.T) {
			t.Helper()
			_, _, err := refreshPrefix(t, cut.count)
			if err == nil {
				t.Fatalf("schema refresh accepted cut %d, want a refusal for %s", cut.count, cut.object)
			}
			detail := explain(err)
			if !strings.Contains(detail, cut.object) || !strings.Contains(detail, cut.reason) {
				t.Fatalf("schema refresh at cut %d: want %s (%s), got %s", cut.count, cut.object, cut.reason, detail)
			}
			t.Logf("schema refresh refused cut %d as expected: %s", cut.count, cut.reason)
		})
	}
}

// cut selects the midpoint locally and a reproducible random prefix in Nightly: a
// checkpoint, or any prefix, but a cut rejected on the release of version.
func (s corpusSchema) cut(t *testing.T, n int, version string) int {
	t.Helper()
	if os.Getenv("MODHOUSE_CORPUS_RANDOM_CUT") != "1" {
		return n / 2
	}
	value := seed(t)
	candidates := s.checkpoints
	if len(candidates) == 0 {
		for k := 1; k < n; k++ {
			candidates = append(candidates, k)
		}
	}
	candidates = slices.DeleteFunc(slices.Clone(candidates), func(k int) bool {
		return slices.ContainsFunc(s.rejectedCuts, func(c corpusRejectedCut) bool { return c.count == k && c.on(version) })
	})

	return candidates[value%uint64(len(candidates))]
}

// explain lists the violations of a ValidationError.
func explain(err error) string {
	var ve *engine.ValidationError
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
		prepare: langfuse(true), topology: "cluster", since: "26.3", why: langfuseSince,
	},
	{
		name: "highlight", repo: "highlight/highlight", commit: "3bf002113e555d1ba3d4df648ed44e3503a27e96",
		match:       regexp.MustCompile(`^backend/clickhouse/migrations/\d+_[^/]*\.up\.sql$`),
		skip:        regexp.MustCompile(`_readonly_`), // a user, a role and grants
		checkpoints: []int{24, 49, 72, 108},
		prepare: func(sql string, _ corpusVars) string {
			return blockColumns(sql, "allow_experimental_block_number_column = 1", "logs_new", "traces_new")
		},
		rejectedCuts: []corpusRejectedCut{
			{release: "26.8", count: 65, object: "logs_sampling_mv", reason: "column with name 'Environment'"},
			{release: "25.5", count: 112, object: "sessions_joined_vw", reason: "Unknown expression identifier `Fingerprint`"},
		},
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
		name: "laminar", repo: "lmnr-ai/lmnr", commit: "dc5f238c06f9f35caf07a2b4b17d5ce05fdef8bc",
		match:    regexp.MustCompile(`^frontend/lib/clickhouse/migrations/\d+_[^/]*\.sql$`),
		byNumber: true, skip: laminarPostgres, after: laminarBoot,
		since: "26.3", refusedFrom: "26.11",
		why: "before 26.3, 7_versioned_datasets needs dateTimeToUUIDv7. From 26.11, 28_indexed_clusters " +
			"tries to create a vector similarity index on ReplacingMergeTree (code 344)",
		// 28_indexed_clusters drops clusters and then creates clusters_v0 over it, which
		// 30_hotfix_clusters_view reads from signal_event_clusters again.
		rejectedCuts: []corpusRejectedCut{
			{count: 28, object: "clusters_v0", reason: "refers to clusters, which does not exist"},
			{count: 29, object: "clusters_v0", reason: "refers to clusters, which does not exist"},
		},
		prepare: func(sql string, v corpusVars) string {
			// The migrations name the database default.
			sql = laminarDefault.ReplaceAllLiteralString(sql, v.db+".")
			// 43_llm_messages creates llm_messages_dict over a table without credentials
			// (the user default of Laminar has no password; 45 drops it): with them, as
			// the dictionaries of laminarBoot, so that a cut at 43 or 44 loads it.
			sql = laminarTableSource.ReplaceAllLiteralString(sql,
				fmt.Sprintf("SOURCE(CLICKHOUSE(USER 'default' PASSWORD '%s' DB '%s' TABLE", v.password, v.db))
			if v.modhouse() {
				// Functions are global, and schema refresh refuses them in a migration
				// until v0.2: the team taking the schema over creates them outside the
				// migrations of modhouse. The schema's own tool created them here (step 1).
				sql = withoutFunctions(sql)
			}

			return strings.ReplaceAll(sql, "database = 'default'", "database = '"+v.db+"'")
		},
	},
	{
		name: "uptrace", repo: "uptrace/uptrace", commit: "060d1cf0d50b5e6f98db7b20f75bb88133dc9572",
		match: uptraceMatch, prepare: uptrace(false), module: uptraceOpaque,
		refusedFrom: "26.8", why: uptraceRefused, after: uptraceAfter,
	},
	{
		name: "uptrace clustered", repo: "uptrace/uptrace", commit: "060d1cf0d50b5e6f98db7b20f75bb88133dc9572",
		match: uptraceMatch, prepare: uptrace(true), topology: "cluster", module: uptraceOpaque,
		refusedFrom: "26.8", why: uptraceRefused, after: uptraceAfter,
	},
	{
		name: "trench", repo: "FrigadeHQ/trench", commit: "43add903dbb140eb573d47032446828d683a82a9",
		match: regexp.MustCompile(`^apps/trench/src/resources/migrations/v\d+_[^/]*\.sql$`),
		prepare: func(sql string, _ corpusVars) string {
			return strings.NewReplacer("{kafka_instance_id}", "main", "{kafka_brokers}", "kafka:9092",
				"{kafka_topic}", "trench_events", "{kafka_partitions}", "1").Replace(sql)
		},
	},
	{
		// A dump of the live schema (its migrations are Ruby), for a Replicated database:
		// no ON CLUSTER, no Keeper arguments (docs/research/SERVER_FACTS.md, "A Replicated
		// database on two shards").
		name: "gitlab", repo: "gitlab-org/gitlab", commit: "83dd5732fc0ba9826085081e01f33bf59917e550",
		raw: "https://gitlab.com/gitlab-org/gitlab/-/raw/", files: []string{"db/click_house/main.sql"},
		topology: "replicated", since: "26.3", refusedFrom: "26.8", why: "25.x: the refreshable views need " +
			"the Keeper feature flag create_if_not_exists; 26.8+ refuses plain columns outside the sorting key " +
			"of an AggregatingMergeTree (allow_dimensions_outside_sorting_key)",
		prepare: func(sql string, v corpusVars) string {
			// The placeholders of its Rake task; one table of a dictionary source qualified
			// (rule dict_query_qualified), as a team taking it over would.
			return strings.NewReplacer("$DICTIONARY_USER", "default", "$DICTIONARY_PASSWORD", v.password,
				"$DICTIONARY_SECURE", "0", "$DICTIONARY_DATABASE", v.db,
				"FROM siphon_organizations", "FROM "+v.db+".siphon_organizations").Replace(sql)
		},
	},
}

// laminarPostgres: the migrations of Laminar from 73 on, whose views read the database
// of the PostgreSQL engine its application creates at boot, directly or through
// dictionaries over it (another database: not a schema modhouse manages).
var laminarPostgres = regexp.MustCompile(`/(7[3-9]|[89]\d|\d{3,})_[^/]*\.sql$`)

var laminarDefault = regexp.MustCompile(`\bdefault\.`)

// laminarTableSource: a ClickHouse dictionary source that starts with its table, without
// credentials (those of laminarBoot start with USER).
var laminarTableSource = regexp.MustCompile(`SOURCE\(CLICKHOUSE\(\s*TABLE`)

// laminarBoot: the dictionaries the application of Laminar creates at boot over tables
// of its database (frontend/instrumentation.ts), as migrations where a view first needs
// them; with credentials, as there. The tables of a QUERY source are qualified: there
// they resolve in the default database of the source user, the database of Laminar only
// when it is default (found by schema refresh).
// Adapted from Laminar's frontend/instrumentation.ts at
// https://github.com/lmnr-ai/lmnr/blob/dc5f238c06f9f35caf07a2b4b17d5ce05fdef8bc/frontend/instrumentation.ts
// Copyright 2024 LMNR AI, Inc. Licensed under the Apache License, Version 2.0 (see LICENSE).
// ModHouse adapts the DDL for test databases, credentials, and migration order.
var laminarBoot = map[string]func(corpusVars) string{
	"45_drop_llm_messages_dict.sql": func(v corpusVars) string {
		return laminarDict(v, "llm_messages_dict (project_id UUID, trace_id UUID, message_hash String, content String)",
			"project_id, trace_id, message_hash", "TABLE 'llm_messages'",
			"LAYOUT(COMPLEX_KEY_CACHE(SIZE_IN_CELLS 131072)) LIFETIME(MIN 30 MAX 60)")
	},
	"46_deduped_content_project_scope.sql": func(v corpusVars) string {
		return laminarDict(v, "deduped_content_dict (project_id UUID, content_hash String, content String)",
			"project_id, content_hash", "TABLE 'deduped_content'", laminarCache)
	},
	"64_unique_content.sql": func(v corpusVars) string {
		return laminarDict(v, "unique_content_dict (project_id UUID, group_id String, content_hash String, "+
			"content String, content_masks Array(Tuple(UInt32, UInt32, String)), pii_checked Bool)",
			"project_id, group_id, content_hash", "TABLE 'unique_content'", laminarCache)
	},
	"65_trace_signal_clusters.sql": func(v corpusVars) string {
		return laminarDict(v, "clusters_dict (project_id UUID, id UUID, signal_id UUID, name String, level UInt8, "+
			"parent_id UUID, path Array(UUID), num_signal_events UInt32, num_children_clusters UInt16, "+
			"created_at DateTime64(9, 'UTC'), updated_at DateTime64(9, 'UTC'))", "project_id, id",
			"QUERY '"+strings.ReplaceAll(laminarClusters, "signal_event_clusters", v.db+".signal_event_clusters")+
				"' INVALIDATE_QUERY 'SELECT max(updated_at), count() FROM "+v.db+".signal_event_clusters'",
			"LAYOUT(COMPLEX_KEY_HASHED()) LIFETIME(MIN 30 MAX 60)")
	},
	"66_pii_dual_storage.sql": func(v corpusVars) string {
		return laminarDict(v, "trace_access_policy_dict (project_id UUID, trace_id UUID, user_id String, metadata String)",
			"project_id, trace_id", "QUERY 'SELECT project_id, trace_id, ifNull(user_id, '''') AS user_id, "+
				"ifNull(metadata, '''') AS metadata FROM "+v.db+".traces_static FINAL'", "LAYOUT(COMPLEX_KEY_DIRECT())")
	},
}

// laminarClusters is the source of clusters_dict: the ancestors of every cluster.
const laminarClusters = `WITH RECURSIVE anc AS (
    SELECT project_id, signal_id, id AS start_id, parent_id, 1 AS depth
    FROM signal_event_clusters FINAL WHERE notEmpty(parent_id)
  UNION ALL
    SELECT a.project_id, a.signal_id, a.start_id, c.parent_id, a.depth + 1
    FROM anc AS a INNER JOIN signal_event_clusters AS c FINAL
      ON c.project_id = a.project_id AND c.signal_id = a.signal_id AND c.id = a.parent_id
    WHERE a.depth < 8 AND notEmpty(c.parent_id)
)
SELECT c.project_id, c.id, c.signal_id, c.name, c.level, c.parent_id, p.path,
       c.num_signal_events, c.num_children_clusters, c.created_at, c.updated_at
FROM signal_event_clusters AS c FINAL
LEFT JOIN (
    SELECT project_id, signal_id, start_id,
           arrayMap(x -> x.2, arraySort(x -> x.1, groupArray((depth, parent_id)))) AS path
    FROM anc GROUP BY project_id, signal_id, start_id
) AS p ON p.project_id = c.project_id AND p.signal_id = c.signal_id AND p.start_id = c.id`

// laminarCache is the cache layout of the content dictionaries of Laminar.
const laminarCache = "LAYOUT(COMPLEX_KEY_CACHE(SIZE_IN_CELLS 262144 ALLOW_READ_EXPIRED_KEYS 1 " +
	"MAX_THREADS_FOR_UPDATES 8 QUERY_WAIT_TIMEOUT_MILLISECONDS 15000)) LIFETIME(MIN 1800 MAX 3600)"

// laminarDict is a dictionary of Laminar over its own database.
func laminarDict(v corpusVars, columns, key, source, rest string) string {
	return fmt.Sprintf("CREATE OR REPLACE DICTIONARY %s\nPRIMARY KEY %s\n"+
		"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '%s' DB '%s' %s))\n%s", columns, key, v.password, v.db, source, rest)
}

// uptraceAfter: the last migration of Uptrace drops service_graph_edges and leaves the
// three views that read it, which no fresh install can create (templated by uptrace).
var uptraceAfter = map[string]func(corpusVars) string{
	"20241218085425_drop_service_graph_processor.up.sql": func(corpusVars) string {
		return "DROP VIEW IF EXISTS metrics_uptrace_service_graph_client_duration_mv ?ON_CLUSTER;\n" +
			"DROP VIEW IF EXISTS metrics_uptrace_service_graph_server_duration_mv ?ON_CLUSTER;\n" +
			"DROP VIEW IF EXISTS metrics_uptrace_service_graph_failed_requests_mv ?ON_CLUSTER\n"
	},
}

// uptrace renders the ClickHouse migrations of Uptrace as its migrator does
// (cmd/uptrace/command/ch.go, the defaults of config/uptrace.yml), clustered or not:
// statements are separated by --migration:split.
func uptrace(cluster bool) func(string, corpusVars) string {
	return func(sql string, v corpusVars) string {
		clause, prefix := "", ""
		if cluster {
			clause, prefix = "ON CLUSTER '{cluster}'", "Replicated"
		}

		// The service graph MVs select all_keys, which their target does not have:
		// ClickHouse refuses it by default (allow_materialized_view_with_bad_select).
		sql = uptraceAllKeys.ReplaceAllLiteralString(sql, "")

		return strings.NewReplacer("--migration:split", ";", "?ON_CLUSTER", clause, "?(REPLICATED)", prefix,
			"?DB.", v.db+".", "?CODEC", "ZSTD(1)", "?SPANS_TTL", "7 DAY", "?METRICS_TTL", "30 DAY",
			"?SPANS_STORAGE", "'default'", "?METRICS_STORAGE", "'default'").Replace(sql)
	}
}

var uptraceAllKeys = regexp.MustCompile(`arrayConcat\((?:[^()]|\([^()]*\))*\) AS all_keys,\s*`)

// uptraceMatch: the SQL migrations of Uptrace; its one Go migration drops the span
// metric views of its config, none by default.
var uptraceMatch = regexp.MustCompile(`^pkg/bunapp/chmigrations/\d+_[^/]*\.up\.sql$`)

const uptraceRefused = "datapoint_minutes: AggregatingMergeTree with plain columns outside the sorting key " +
	"needs allow_dimensions_outside_sorting_key"

// uptraceOpaque: tracing_data is a Merge table over a regex of tables, which the graph
// cannot follow; a team taking Uptrace over declares it opaque.
const uptraceOpaque = "objects:\n  tracing_data: {opaque: true}\n"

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

		sql = strings.NewReplacer("{CLICKHOUSE_CLUSTER_CLAUSE}", clause, "{CLICKHOUSE_REPLICATION_PREFIX}", prefix).
			Replace(sql)

		return blockColumns(sql, "enable_block_number_column = 1, enable_block_offset_column = 1", "scores",
			"dataset_run_items_rmt")
	}
}

// blockColumnsAlter matches an ALTER that turns the block columns on.
var blockColumnsAlter = regexp.MustCompile(`(?is)^ALTER TABLE \S+\s[^;]*MODIFY SETTING (enable|allow_experimental)_block_number_column\b`)

// blockColumns creates tables with the settings of the block columns, and leaves out the
// ALTER that turns them on later: the patch releases of December 2026 (26.8 and newer)
// refuse it on an existing table, also when the value stays (code 36).
func blockColumns(sql, settings string, tables ...string) string {
	var out []string
	changed := false
	for _, st := range sqlfile.Statements(sql) {
		if len(st.Tokens) == 0 {
			continue
		}
		q := sql[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End]
		c, _ := sqlfile.ParseCreate(st)
		switch {
		case blockColumnsAlter.MatchString(q):
			changed = true

			continue
		case c.Kind == sqlfile.Table && slices.Contains(tables, c.Name):
			changed = true
			if strings.Contains(q, "SETTINGS ") {
				q += ", " + settings
			} else {
				q += "\nSETTINGS " + settings
			}
		}
		out = append(out, q)
	}
	if !changed {
		return sql
	}
	if len(out) == 0 {
		return "SELECT 1;\n" // the migration keeps its number
	}

	return strings.Join(out, ";\n\n") + ";\n"
}
