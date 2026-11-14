package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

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
	if got := defaultSuites(Env{Topology: topoSingle}); slices.Contains(got, SuiteFault) {
		t.Fatalf("single runs fault: %v", got)
	}
}

// The jobs of local: the corpus, the server configs, the matrix, then examples and
// cross; offsets from 10 in steps of 10, every compose project distinct.
func TestLocalJobs(t *testing.T) {
	jobs := LocalPlan{
		Versions: []string{"25.5", "26.10"}, Topologies: topologies, Configs: serverConfigs,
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
		"ClickHouse 25.5, cluster", "ClickHouse 25.5, single", "ClickHouse 26.10, cluster", "ClickHouse 26.10, single",
		"examples/shop", "cross-version schema.lock",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got  %v\nwant %v", names, want)
	}
}

func TestParseEnvs(t *testing.T) {
	got, err := parseEnvs(envList(serverConfigs, true), true)
	if err != nil || !reflect.DeepEqual(got, serverConfigs) {
		t.Fatalf("server configs: %v, %v", got, err)
	}
	if _, err := parseEnvs("26.3:replicated", false); err == nil {
		t.Fatal("unknown topology accepted")
	}
	if got, _ := parseEnvs("", false); len(got) != 0 {
		t.Fatalf("empty list: %v", got)
	}
}

// The workflows take the releases from here: every release of the set on both
// topologies, head optional.
func TestWorkflowMatrix(t *testing.T) {
	pr, err := WorkflowMatrix("pr")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(pr.Integration.Include); n != len(prVersions)*len(topologies) {
		t.Fatalf("pr integration: %d jobs", n)
	}
	if pr.Corpus.Include[0].Args != "env --suites corpus --version 25.5 --topology cluster" {
		t.Fatalf("pr corpus: %+v", pr.Corpus.Include[0])
	}
	if len(pr.ServerConfig.Include) != len(serverConfigs) || len(pr.Cross.Include) != 1 {
		t.Fatalf("pr: %+v", pr)
	}
	nightly, err := WorkflowMatrix("nightly")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range nightly.Integration.Include {
		if e.Optional != strings.HasPrefix(e.Name, "head") {
			t.Errorf("nightly %s: optional %v", e.Name, e.Optional)
		}
	}
	if len(nightly.ServerConfig.Include) != 0 || len(nightly.Cross.Include) != len(nightlyCross) ||
		!nightly.Cross.Include[1].Optional {
		t.Fatalf("nightly: %+v", nightly)
	}
	if _, err := WorkflowMatrix("weekly"); err == nil {
		t.Fatal("unknown set accepted")
	}
}
