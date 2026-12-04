package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Env is a ClickHouse of the test bed: a release, a topology (single: one server;
// cluster: two replicas and Keeper, cluster "modhouse"; replicated: the cluster on two
// shards of two replicas, database modhouse with engine Replicated), optionally a server
// configuration that differs from the defaults (docker/<config>), and an offset of the
// host ports, so that several environments run at once.
type Env struct {
	Version  string
	Topology string
	Config   string // "", odd or eager
	Offset   int
	// Suffix names the compose project next to others of the same topology.
	Suffix string
	// Codec is the default compression codec of the odd configuration.
	Codec string
}

const (
	password       = "modhouse"
	clusterName    = "modhouse"
	topoSingle     = "single"
	topoCluster    = "cluster"
	topoReplicated = "replicated"
	configOdd      = "odd"
	configEager    = "eager"
)

// IsCluster reports whether the environment is a cluster (of the cluster or the
// replicated topology).
func (e Env) IsCluster() bool { return e.Topology == topoCluster || e.Topology == topoReplicated }

// Sharded reports whether the cluster has two shards of two replicas (docker/shards):
// the replicated topology, and the plain cluster of a release in shardedVersions.
func (e Env) Sharded() bool {
	return e.Topology == topoReplicated ||
		e.Topology == topoCluster && e.Config == "" && slices.Contains(shardedVersions, e.Version)
}

// Name describes the environment for a person, e.g. "ClickHouse 26.8, cluster".
func (e Env) Name() string {
	s := "ClickHouse " + e.Version + ", " + e.Topology
	if e.Sharded() && e.Topology == topoCluster {
		s += " (2 shards)"
	}
	if e.Config != "" {
		s += ", server config " + e.Config
	}

	return s
}

// shards is the number of shards of the environment.
func (e Env) shards() int {
	if e.Sharded() {
		return 2
	}

	return 1
}

// Port is the native port of ch1 (or of the single server); HTTPPort its HTTP port.
func (e Env) Port() int {
	if e.IsCluster() {
		return 29000 + e.Offset
	}

	return 19000 + e.Offset
}

// HTTPPort is the HTTP port of ch1 (or of the single server).
func (e Env) HTTPPort() int {
	if e.IsCluster() {
		return 28123 + e.Offset
	}

	return 18123 + e.Offset
}

// Project is the name of the compose project.
func (e Env) Project() string {
	if e.Suffix == "" {
		return "modhouse-" + e.Topology
	}

	return "modhouse-" + e.Topology + "-" + e.Suffix
}

// composeEnv are the variables of the compose files.
func (e Env) composeEnv() []string {
	out := []string{
		"CH_VERSION=" + e.Version,
		"CH_PORT=" + strconv.Itoa(e.Port()),
		"CH_HTTP_PORT=" + strconv.Itoa(e.HTTPPort()),
	}
	if e.IsCluster() {
		out = append(out, "CH2_PORT="+strconv.Itoa(e.Port()+1), "CH2_HTTP_PORT="+strconv.Itoa(e.HTTPPort()+1))
	}
	if e.Sharded() {
		out = append(out, "CH3_PORT="+strconv.Itoa(e.Port()+2), "CH3_HTTP_PORT="+strconv.Itoa(e.HTTPPort()+2),
			"CH4_PORT="+strconv.Itoa(e.Port()+3), "CH4_HTTP_PORT="+strconv.Itoa(e.HTTPPort()+3))
	}
	if e.Codec != "" {
		out = append(out, "ODD_CODEC="+e.Codec)
	}

	return out
}

// composeArgs are the arguments of docker compose before its subcommand.
func (e Env) composeArgs(root string) []string {
	args := []string{"compose", "-f", filepath.Join(root, "docker", topoCluster, "compose.yml")}
	if e.Topology == topoSingle {
		args[2] = filepath.Join(root, "docker", topoSingle, "compose.yml")
	}
	if e.Config != "" {
		args = append(args, "-f", filepath.Join(root, "docker", e.Config, "compose."+e.Topology+".yml"))
	}
	if e.Sharded() {
		args = append(args, "-f", filepath.Join(root, "docker", "shards", "compose.cluster.yml"))
	}

	return append(args, "-p", e.Project())
}

// ComposeCommand is the docker compose command of the environment as one shell line,
// for the partial ON CLUSTER test (MODHOUSE_TEST_COMPOSE), which stops a replica.
func (e Env) ComposeCommand(root string) string {
	parts := make([]string, 0, 8)
	for _, kv := range e.composeEnv() {
		k, v, _ := strings.Cut(kv, "=")
		parts = append(parts, k+"="+shellQuote(v)) // a quoted name would not be an assignment
	}
	parts = append(parts, "docker")
	for _, a := range e.composeArgs(root) {
		parts = append(parts, shellQuote(a))
	}

	return strings.Join(parts, " ")
}

// TestEnv are the variables the integration and e2e tests read (internal/chtest).
func (e Env) TestEnv(root string) []string {
	dsns := []string{e.dsn(0)}
	for i := 1; i < e.replicas(); i++ {
		dsns = append(dsns, e.dsn(i))
	}

	return []string{
		"MODHOUSE_TEST_DSN=" + e.dsn(0),
		"MODHOUSE_TEST_REPLICA_DSNS=" + strings.Join(dsns, " "),
		"MODHOUSE_TEST_TOPOLOGY=" + e.Topology,
		"MODHOUSE_TEST_CLUSTER=" + clusterName,
		fmt.Sprintf("MODHOUSE_TEST_HTTP_URL=http://localhost:%d", e.HTTPPort()),
		"MODHOUSE_TEST_COMPOSE=" + e.ComposeCommand(root),
		"MODHOUSE_TEST_SHARDS=" + strconv.Itoa(e.shards()),
		"MODHOUSE_TEST_SERVER_CONFIG=" + e.Config,
	}
}

// dsn is the DSN of database modhouse on replica i (ch1 is 0).
func (e Env) dsn(i int) string {
	return fmt.Sprintf("clickhouse://default:%s@localhost:%d/modhouse", password, e.Port()+i)
}

// replicas is the number of servers of the environment.
func (e Env) replicas() int {
	if !e.IsCluster() {
		return 1
	}

	return 2 * e.shards()
}

// Up starts the environment and waits until every server answers on its published
// HTTP port: the image's entrypoint answers the healthcheck from a temporary server
// that listens only inside the container while it creates the database. In the
// replicated topology database modhouse, which the entrypoint creates on every server,
// is created again with engine Replicated.
func (e Env) Up(ctx context.Context, r *Runner) error {
	if e.Config == configOdd {
		r.Logf("odd: default_compression_codec %s", e.Codec)
	}
	if err := r.Compose(ctx, e, "up", "-d", "--wait"); err != nil {
		return err
	}
	ports := []int{e.HTTPPort()}
	if e.IsCluster() {
		ports = append(ports, e.HTTPPort()+1)
	}
	if e.Sharded() {
		ports = append(ports, e.HTTPPort()+2, e.HTTPPort()+3)
	}
	for _, p := range ports {
		if err := waitPing(ctx, p); err != nil {
			return err
		}
	}
	if e.Topology != topoReplicated {
		return nil
	}

	return r.Compose(ctx, e, "exec", "-T", "ch1", "clickhouse-client", "--password", password, "-n", "-q",
		"DROP DATABASE modhouse ON CLUSTER "+clusterName+" SYNC; "+
			"CREATE DATABASE modhouse ON CLUSTER "+clusterName+
			" ENGINE = Replicated('/clickhouse/databases/modhouse', '{shard}', '{replica}')")
}

// Down stops the environment and removes its volumes.
func (e Env) Down(ctx context.Context, r *Runner) error {
	return r.Compose(context.WithoutCancel(ctx), e, "down", "-v")
}

// Logs prints the container state and recent logs before a failed environment is removed,
// and the error log of each server (serverErrors).
func (e Env) Logs(ctx context.Context, r *Runner) {
	bg := context.WithoutCancel(ctx)
	var ids strings.Builder
	filter := "label=com.docker.compose.project=" + e.Project()
	if err := r.run(bg, nil, &ids, "docker", "ps", "-aq", "--filter", filter); err == nil && ids.Len() > 0 {
		const state = "{{.Name}} status={{.State.Status}} exit={{.State.ExitCode}}" +
			" oom={{.State.OOMKilled}} restarts={{.RestartCount}}"
		_ = r.Run(bg, nil, "docker", append([]string{"inspect", "--format", state}, strings.Fields(ids.String())...)...)
	}
	_ = r.Compose(bg, e, "logs", "--tail", "200")
	for id := range strings.FieldsSeq(ids.String()) {
		r.serverErrors(bg, id)
	}
}

// serverErrorLog is the error log of the server in the image: the server logs to files,
// so a crash and its stack trace (level Fatal) are not in the output of docker logs.
const serverErrorLog = "/var/log/clickhouse-server/clickhouse-server.err.log"

// serverErrors prints the Fatal lines and the tail of the error log of the server in
// container id, also of a stopped one; nothing when it has none (Keeper).
func (r *Runner) serverErrors(ctx context.Context, id string) {
	dir, err := os.MkdirTemp("", "modhouse-ci-log")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "err.log")
	if exec.CommandContext(ctx, "docker", "cp", id+":"+serverErrorLog, file).Run() != nil {
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	r.Logf("--- %s of container %s:\n%s", serverErrorLog, id, errorExcerpt(string(data)))
}

// errorExcerpt is what serverErrors prints of an error log: its Fatal lines (a crash),
// at most maxFatal, then its last tailLines lines (the error log also has every error of
// a query of the tests).
func errorExcerpt(log string) string {
	const maxFatal, tailLines = 200, 30
	lines := strings.Split(strings.TrimRight(log, "\n"), "\n")
	var b strings.Builder
	fatal := 0
	for _, l := range lines {
		if strings.Contains(l, "<Fatal>") && fatal < maxFatal {
			fatal++
			b.WriteString(l + "\n")
		}
	}
	fmt.Fprintf(&b, "(%d Fatal lines; the last %d lines:)\n", fatal, min(tailLines, len(lines)))
	for _, l := range lines[max(len(lines)-tailLines, 0):] {
		b.WriteString(l + "\n")
	}

	return b.String()
}

// waitPing waits up to a minute until the HTTP interface on port answers /ping.
func waitPing(ctx context.Context, port int) error {
	url := fmt.Sprintf("http://localhost:%d/ping", port)
	deadline := time.Now().Add(time.Minute)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s does not answer after a minute", errFailed, url)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Runner runs the commands of a job with its output in one place (the terminal, or the
// log of an environment of `local`), from the root of the repository.
type Runner struct {
	Root string
	Out  io.Writer
}

// Logf prints a line of the runner.
func (r *Runner) Logf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.Out, format+"\n", args...)
}

// Run runs a command with extra environment variables.
func (r *Runner) Run(ctx context.Context, env []string, name string, args ...string) error {
	return r.run(ctx, env, r.Out, name, args...)
}

func (r *Runner) run(ctx context.Context, env []string, stdout io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = r.Root
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = stdout, r.Out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}

	return nil
}

// Compose runs a docker compose subcommand of the environment.
func (r *Runner) Compose(ctx context.Context, e Env, args ...string) error {
	return r.Run(ctx, e.composeEnv(), "docker", append(e.composeArgs(r.Root), args...)...)
}

// shellQuote quotes s for sh when it needs it.
func shellQuote(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plain(r) }) < 0 {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
