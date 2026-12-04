package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestOutputSeparatesDiagnostics(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer
	runner := Runner{Root: t.TempDir(), Out: &log}
	out, err := runner.output(t.Context(), "sh", "-c", `
printf '%s\n' 'dead function'
printf '%s\n' 'go: downloading example.com/tool' >&2
`)
	if err != nil || out != "dead function" || log.String() != "go: downloading example.com/tool\n" {
		t.Fatalf("stdout %q, diagnostics %q, error %v", out, log.String(), err)
	}
}

func TestErrorExcerpt(t *testing.T) {
	t.Parallel()

	var log strings.Builder
	for i := range 40 {
		log.WriteString("<Error> query " + strconv.Itoa(i) + "\n")
		if i == 5 {
			log.WriteString("<Fatal> BaseDaemon: Received signal 11\n")
		}
	}
	got := errorExcerpt(log.String())
	want := "<Fatal> BaseDaemon: Received signal 11\n(1 Fatal lines; the last 30 lines:)\n<Error> query 10\n"
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "<Error> query 39\n") || strings.Count(got, "\n") != 32 {
		t.Fatalf("excerpt:\n%s", got)
	}
	if got := errorExcerpt("<Error> one\n"); got != "(0 Fatal lines; the last 1 lines:)\n<Error> one\n" {
		t.Fatalf("short log: %q", got)
	}
}

func TestEnvPortsAndProject(t *testing.T) {
	for _, tc := range []struct {
		env            Env
		port, http     int
		project, extra string
	}{
		{Env{Version: "26.8", Topology: topoSingle}, 19000, 18123, "modhouse-single", ""},
		{
			Env{Version: "26.8", Topology: topoCluster, Offset: 30, Suffix: "matrix268"},
			29030, 28153,
			"modhouse-cluster-matrix268", "CH2_PORT=29031",
		},
	} {
		if tc.env.Port() != tc.port || tc.env.HTTPPort() != tc.http || tc.env.Project() != tc.project {
			t.Errorf("%+v: ports %d %d, project %s", tc.env, tc.env.Port(), tc.env.HTTPPort(), tc.env.Project())
		}
		if tc.extra != "" && !slices.Contains(tc.env.composeEnv(), tc.extra) {
			t.Errorf("%+v: compose env %v lacks %s", tc.env, tc.env.composeEnv(), tc.extra)
		}
	}
}

// The compose command of the partial ON CLUSTER test is one shell line: the codec of
// the odd configuration has parentheses and is quoted.
func TestComposeCommand(t *testing.T) {
	e := Env{Version: "25.5", Topology: topoCluster, Config: configOdd, Codec: "ZSTD(1)", Suffix: "x"}
	got := e.ComposeCommand("/repo")
	want := "CH_VERSION=25.5 CH_PORT=29000 CH_HTTP_PORT=28123 CH2_PORT=29001 CH2_HTTP_PORT=28124 " +
		"ODD_CODEC='ZSTD(1)' docker compose -f /repo/docker/cluster/compose.yml " +
		"-f /repo/docker/odd/compose.cluster.yml -p modhouse-cluster-x"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestSuites(t *testing.T) {
	got, err := parseSuites("e2e, integration,fault,e2e")
	if err != nil || !reflect.DeepEqual(got, []string{SuiteIntegration, SuiteFault, SuiteE2E}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := parseSuites("integration,unit"); err == nil {
		t.Fatal("unknown suite accepted")
	}
	if got := defaultSuites(Env{Topology: topoSingle}); !slices.Contains(got, SuiteFault) {
		t.Fatalf("single does not run fault (the faults of its lock): %v", got)
	}
	if got := defaultSuites(Env{Topology: topoReplicated}); slices.Contains(got, SuiteE2E) {
		t.Fatalf("replicated runs e2e: %v", got)
	}
}

// The jobs of local: the corpus, the server configs, the matrix, then examples and
// cross; offsets from 10 in steps of 10, every compose project distinct.
func TestLocalJobs(t *testing.T) {
	jobs := LocalPlan{
		Matrix: append(crossEnvs([]string{"25.5", "26.10"}, topologies), replicatedEnvs[1]), Configs: serverConfigs,
		Corpus: localCorpus[:1], Examples: true, Cross: true,
	}.Jobs()
	names := make([]string, len(jobs))
	projects := map[string]bool{}
	for i, j := range jobs {
		names[i] = j.Name()
		if j.Env.Offset != (i+1)*10 {
			t.Errorf("%s: offset %d", j.Name(), j.Env.Offset)
		}
		if j.Kind == kindMatrix || j.Kind == kindCorpus {
			p := j.Env.Project()
			if projects[p] {
				t.Errorf("project %s twice", p)
			}
			projects[p] = true
		}
	}
	want := []string{
		"corpus, ClickHouse 26.3, cluster",
		"ClickHouse 25.5, cluster, server config odd", "ClickHouse 26.10, single, server config eager",
		"ClickHouse 25.5, cluster", "ClickHouse 25.5, single", "ClickHouse 26.10, cluster (2 shards)", "ClickHouse 26.10, single",
		"ClickHouse 26.10, replicated",
		"examples (shop, starter)", "cross-version schema.lock",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got  %v\nwant %v", names, want)
	}
}

func TestParseEnvs(t *testing.T) {
	got, err := parseEnvs("odd:25.5:cluster eager:26.10:single", true)
	if err != nil || !reflect.DeepEqual(got, serverConfigs) {
		t.Fatalf("server configs: %v, %v", got, err)
	}
	if _, err := parseEnvs("26.3:sharded", false); err == nil {
		t.Fatal("unknown topology accepted")
	}
	if got, _ := parseEnvs("", false); len(got) != 0 {
		t.Fatalf("empty list: %v", got)
	}
}

// Every environment of commit is in full, so full finds what commit finds; each group
// runs -race in exactly one environment.
func TestGroups(t *testing.T) {
	commit, _ := GroupByName(groupCommit)
	full, err := GroupByName(groupFull)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range commit.Matrix {
		if !slices.Contains(full.Matrix, e) {
			t.Errorf("commit %s is not in full", e.Name())
		}
	}
	for _, e := range commit.Corpus {
		if !slices.Contains(full.Corpus, e) {
			t.Errorf("commit corpus %s is not in full", e.Name())
		}
	}
	for name, g := range map[string]Group{groupCommit: commit, groupFull: full} {
		jobs := LocalPlan(g).Jobs()
		race := 0
		for _, j := range jobs {
			if j.Race {
				race++
				if j.Env.Version != raceEnv.Version || j.Env.Topology != raceEnv.Topology || j.Env.Config != "" {
					t.Errorf("%s: -race on %s", name, j.Name())
				}
			}
		}
		if race != 1 {
			t.Errorf("%s: -race in %d environments", name, race)
		}
	}
	if n := len(LocalPlan(full).Jobs()); n != 21 {
		t.Errorf("full: %d environments", n)
	}
	if _, err := GroupByName("weekly"); err == nil {
		t.Fatal("unknown group accepted")
	}
}

// A narrowed run without raceEnv still runs -race once.
func TestRaceFallback(t *testing.T) {
	jobs := LocalPlan{Matrix: []Env{{Version: "25.5", Topology: topoSingle}, {Version: "26.3", Topology: topoSingle}}}.Jobs()
	if !jobs[0].Race || jobs[1].Race {
		t.Fatalf("race: %v %v", jobs[0].Race, jobs[1].Race)
	}
}

func TestNarrowMatrix(t *testing.T) {
	commit, _ := GroupByName(groupCommit)
	if got := narrowMatrix(commit.Matrix, nil, nil); !reflect.DeepEqual(got, commit.Matrix) {
		t.Fatalf("unchanged: %v", got)
	}
	single := topoSingle
	if got := narrowMatrix(commit.Matrix, nil, &single); len(got) != 2 || got[1].Version != "26.10" ||
		got[1].Topology != topoSingle {
		t.Fatalf("topology: %v", got)
	}
	empty := ""
	if got := narrowMatrix(commit.Matrix, &empty, nil); len(got) != 0 {
		t.Fatalf("empty list: %v", got)
	}
}

// The workflows read the groups: a pull request runs commit, the night runs full with
// the nightly releases; head is optional, -race is in one job.
func TestWorkflowMatrix(t *testing.T) {
	pr, err := WorkflowMatrix(groupCommit)
	if err != nil {
		t.Fatal(err)
	}
	commit, _ := GroupByName(groupCommit)
	if len(pr.Integration.Include) != len(commit.Matrix) || len(pr.Corpus.Include) != len(commit.Corpus) ||
		len(pr.ServerConfig.Include) != len(serverConfigs) || len(pr.Cross.Include) != 1 {
		t.Fatalf("commit: %+v", pr)
	}
	if pr.Corpus.Include[0].Args != "env --suites corpus --version 26.10 --topology cluster" {
		t.Fatalf("commit corpus: %+v", pr.Corpus.Include[0])
	}
	nightly, err := WorkflowMatrix(groupFull)
	if err != nil {
		t.Fatal(err)
	}
	all := (len(prVersions) + len(nightlyVersions)) * len(topologies)
	if len(nightly.Integration.Include) != all+len(replicatedEnvs) || len(nightly.Corpus.Include) != all+1 ||
		len(nightly.ServerConfig.Include) != len(serverConfigs) || len(nightly.Cross.Include) != 1+len(nightlyCross) {
		t.Fatalf("full: %+v", nightly)
	}
	race := 0
	for _, e := range nightly.Integration.Include {
		if e.Optional != strings.HasPrefix(e.Name, "head") {
			t.Errorf("nightly %s: optional %v", e.Name, e.Optional)
		}
		if !strings.Contains(e.Args, "--race=false") {
			race++
		}
	}
	if race != 1 || nightly.Cross.Include[2].Optional || !nightly.Cross.Include[3].Optional {
		t.Fatalf("full: %d jobs with -race, cross %+v", race, nightly.Cross.Include)
	}
	if _, err := WorkflowMatrix("weekly"); err == nil {
		t.Fatal("unknown group accepted")
	}
}

// The replicated topology runs on two shards of two replicas: the tests get the DSN of
// every replica, ports in a row from ch1.
func TestReplicatedTestEnv(t *testing.T) {
	e := Env{Version: "26.10", Topology: topoReplicated, Offset: 10}
	if !e.Sharded() || !e.IsCluster() || e.Name() != "ClickHouse 26.10, replicated" {
		t.Fatalf("env: sharded %v, cluster %v, %s", e.Sharded(), e.IsCluster(), e.Name())
	}
	var dsns string
	for _, kv := range e.TestEnv("/repo") {
		if v, ok := strings.CutPrefix(kv, "MODHOUSE_TEST_REPLICA_DSNS="); ok {
			dsns = v
		}
	}
	if f := strings.Fields(dsns); len(f) != 4 || !strings.Contains(f[3], "localhost:29013/modhouse") {
		t.Fatalf("replica DSNs: %q", dsns)
	}
}

// The history of an example may be rewritten: check then compares with HEAD. A new
// migration, or a change outside the migrations, keeps the base.
func TestExampleBase(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer
	r := Runner{Root: t.TempDir(), Out: &log}
	git := func(args ...string) {
		t.Helper()
		if err := r.Run(t.Context(), nil, "git", append([]string{
			"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(r.Root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := func() string {
		t.Helper()
		b, err := r.exampleBase(t.Context(), "shop", "main")
		if err != nil {
			t.Fatal(err)
		}

		return b
	}
	migration := "examples/shop/modules/shop/migrations/20260101000000_orders.sql"
	git("init", "-q", "-b", "main")
	write(migration, "-- +modhouse up\nSELECT 1;\n")
	write("examples/starter/modules/app/migrations/20260101000000_a.sql", "-- +modhouse up\nSELECT 1;\n")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "change")

	write("examples/shop/modules/shop/migrations/20260201000000_new.sql", "-- +modhouse up\nSELECT 2;\n")
	write("examples/shop/modules/shop/schema/orders.sql", "CREATE TABLE orders (id UInt64);\n")
	write("examples/starter/modules/app/migrations/20260101000000_a.sql", "-- +modhouse up\nSELECT 3;\n")
	if b := base(); b != "main" {
		t.Fatalf("a new migration of the shop, an edit of another example: base %q", b)
	}
	write(migration, "-- +modhouse up\nSELECT 4;\n")
	if b := base(); b != headRef || !strings.Contains(log.String(), migration) {
		t.Fatalf("an edited migration: base %q, log %q", b, log.String())
	}
	write(migration, "-- +modhouse up\nSELECT 1;\n")
	git("mv", migration, "examples/shop/modules/shop/migrations/20260101000000_renamed.sql")
	if b := base(); b != headRef {
		t.Fatalf("a renamed migration: base %q", b)
	}
	if b, err := r.exampleBase(t.Context(), "shop", headRef); err != nil || b != headRef {
		t.Fatalf("base HEAD: %q, %v", b, err)
	}
}
