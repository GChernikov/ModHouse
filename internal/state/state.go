// Package state reads and writes the state tables (docs/spec/STATE_TABLES.md): the
// event journal of migration versions and the Keeper lock.
//
// Rows of the journal are only ever inserted.
package state

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Tables are the names of the state tables (docs/spec/STATE_TABLES.md).
type Tables struct {
	Versions string
	Lock     string
}

// DefaultTables returns modhouse_versions, modhouse_lock.
func DefaultTables() Tables {
	return Tables{Versions: "modhouse_versions", Lock: "modhouse_lock"}
}

// WithDefaults returns t with its empty names set to the defaults.
func (t Tables) WithDefaults() Tables {
	d := DefaultTables()

	return Tables{
		Versions: cmp.Or(t.Versions, d.Versions),
		Lock:     cmp.Or(t.Lock, d.Lock),
	}
}

// Names returns the names of the tables.
func (t Tables) Names() []string { return []string{t.Versions, t.Lock} }

// Has reports whether name is one of the tables or a generation of the lock of a single
// server.
func (t Tables) Has(name string) bool {
	_, gen := t.LockGeneration(name)

	return gen || slices.Contains(t.Names(), name)
}

// Like returns the state table name is named like, in any case: a table, or the
// generations of the lock (<lock>_g<N>).
func (t Tables) Like(name string) (string, bool) {
	for _, n := range t.Names() {
		if strings.EqualFold(n, name) {
			return n, true
		}
	}
	if _, ok := (Tables{Lock: strings.ToLower(t.Lock)}).LockGeneration(strings.ToLower(name)); ok {
		return t.Lock + generationInfix + "<N>", true
	}

	return "", false
}

// generationInfix is between the name of the lock table and the number of a generation.
const generationInfix = "_g"

// LockGeneration reports whether name is a generation of the lock of a single server,
// <lock>_g<N> (N from 1, no leading zero), and its number.
func (t Tables) LockGeneration(name string) (uint64, bool) {
	digits, ok := strings.CutPrefix(name, t.Lock+generationInfix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != digits {
		return 0, false
	}

	return n, true
}

// lockGenerationName is the table of generation n of the lock.
func (t Tables) lockGenerationName(n uint64) string {
	return t.Lock + generationInfix + strconv.FormatUint(n, 10)
}

// Config configures a Store.
type Config struct {
	Tables Tables
	// Database is the connection database, recorded in the log_comment of every
	// statement (Marker); the Keeper path of the lock table ends with it.
	Database string
	// Cluster is the cluster of ON CLUSTER for state DDL and of the distributed DDL
	// queue, with macros expanded; "" in single topology.
	Cluster string
	// Replicated (with Cluster) is a database with engine Replicated: state DDL without
	// ON CLUSTER (its log applies it on every replica), with the explicit Keeper path of
	// Engine allowed; unfinished DDL is the lag of an active replica behind that log.
	Replicated bool
	// DDLQueue is the Keeper path of the distributed DDL queue (distributed_ddl.path of
	// the server); "" is DefaultDDLQueue.
	DDLQueue string
	// Engine of the state tables; "{table}" is replaced with the table name.
	Engine string
	// InsertQuorum of state writes in cluster topology: > 0 as given, 0 the number of
	// replicas of the versions table (system.replicas), < 0 off.
	InsertQuorum int
	// Settings are added to state writes and DDL (and to user SQL, see DDLSettings).
	Settings map[string]string
	// Run is the identifier of the run, in the Marker of every statement.
	Run string
	// AppliedBy and ToolVersion are recorded with every row.
	AppliedBy   string
	ToolVersion string
	// Recorded, when set, gets every event Record writes, before the write: also an
	// event whose write fails.
	Recorded func(Event)
}

// Conn is the subset of *sql.DB, *sql.Conn and *sql.Tx used by the package.
type Conn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store reads and writes the state tables of the connection database.
type Store struct {
	db  *sql.DB
	cfg Config
	ddl clickhouse.Settings // DDLSettings of cfg

	mu       sync.Mutex
	quorum   int
	resolved bool
}

// New returns a Store.
func New(db *sql.DB, cfg Config) *Store {
	cfg.Tables = cfg.Tables.WithDefaults()
	ddl, err := DDLSettings(cfg.Cluster != "", cfg.Replicated, cfg.Settings)
	if err != nil {
		// Rejected when the Engine is created; keep only the safe part here.
		ddl = clickhouse.Settings{OutputModeSetting: outputMode(cfg.Replicated)}
	}

	return &Store{db: db, cfg: cfg, ddl: ddl}
}

// Tables returns the state table names.
func (s *Store) Tables() Tables { return s.cfg.Tables }

// OutputModeSetting is the setting modhouse fixes on a cluster: 'throw', so that an
// ON CLUSTER statement is done only when every host has executed it; in a Replicated
// database 'throw_only_active', so that it is done when every active replica has (an
// inactive one applies the log of the database in its order when it is back).
const OutputModeSetting = "distributed_ddl_output_mode"

// ErrOutputModeOverride is returned when the settings try to change the DDL output mode.
var ErrOutputModeOverride = errcode.New("config_invalid",
	OutputModeSetting+" is fixed by the topology ('throw', 'throw_only_active' in a Replicated database) "+
		"and cannot be overridden")

// CommentSetting carries the Marker of every statement modhouse sends.
const CommentSetting = "log_comment"

// ErrCommentOverride is returned when the settings try to set log_comment.
var ErrCommentOverride = errcode.New("config_invalid",
	CommentSetting+" marks the statements of modhouse and cannot be set")

// Marker is the log_comment of the statements modhouse sends: a JSON object with the
// tool, the database, the run (Config.Run) and, for user SQL, the file, the section of
// a migration (up, down; none for a schema file) and the number of the statement in it,
// from 1. Queued distributed DDL keeps it in the settings of its entry, which is how
// UnfinishedDDL finds the tasks of the database without parsing their query text;
// query_log shows it too, so a failed run can be read back from the server
// (docs/spec/STATE_TABLES.md, "Common rules").
func (s *Store) Marker(file, section string, statement int) string {
	return marker{
		Tool: markerTool, Database: s.cfg.Database, Run: s.cfg.Run, File: file, Section: section, Statement: statement,
	}.String()
}

// marker is the JSON of Marker. Tool comes first: ownEntries finds the entries of
// modhouse by the text markerPrefix, which json.Marshal writes without spaces.
type marker struct {
	Tool      string `json:"tool"`
	Database  string `json:"database"`
	Run       string `json:"run,omitempty"`
	File      string `json:"file,omitempty"`
	Section   string `json:"section,omitempty"`
	Statement int    `json:"statement,omitempty"`
}

func (m marker) String() string {
	b, _ := json.Marshal(m) //nolint:errchkjson // strings and an int

	return string(b)
}

const (
	markerTool   = "modhouse"
	markerPrefix = `{"tool":"` + markerTool + `"`
)

// DDLSettings returns the per-query settings for DDL and user SQL: the configured
// settings plus, on a cluster, distributed_ddl_output_mode = 'throw' ('throw_only_active'
// in a Replicated database), and unless configured:
//
//   - database_atomic_wait_for_drop_and_detach_synchronously = 1: every DROP is SYNC. An
//     MV dropped without SYNC and created again under its name loses its source edge on
//     25.5 when the old one shuts down late (ClickHouse #86413; H10 found it in the
//     migrations of Highlight): the new MV would fire on no table;
//   - on a cluster, alter_sync = 2: an ALTER ON CLUSTER of a Replicated table runs on one
//     replica of each shard and reaches the others by replication, so "finished on every
//     host" means every replica has the change only when the initiator waits for all
//     (docs/research/SERVER_FACTS.md, A2). Mutations stay asynchronous: a synchronous
//     one would hold the distributed DDL queue of the cluster until it ends on every
//     replica (a migration that needs its result sets mutations_sync itself).
//
// The output mode and log_comment cannot be overridden.
func DDLSettings(cluster, replicated bool, settings map[string]string) (clickhouse.Settings, error) {
	out := make(clickhouse.Settings, len(settings)+3)
	out["database_atomic_wait_for_drop_and_detach_synchronously"] = 1
	if cluster {
		out["alter_sync"] = 2
	}
	mode := outputMode(replicated)
	for k, v := range settings {
		switch {
		case k == OutputModeSetting && v != mode:
			return nil, ErrOutputModeOverride
		case k == CommentSetting:
			return nil, ErrCommentOverride
		}
		out[k] = v
	}
	if cluster {
		out[OutputModeSetting] = mode
	}

	return out, nil
}

// outputMode is the fixed distributed_ddl_output_mode: 'throw' fails a distributed
// DDL statement unless every host executed it, 'throw_only_active' unless every active
// replica of the Replicated database did.
func outputMode(replicated bool) string {
	if replicated {
		return "throw_only_active"
	}

	return "throw"
}

func (s *Store) cluster() bool { return s.cfg.Cluster != "" }

// ddlContext carries the settings of state DDL.
func (s *Store) ddlContext(ctx context.Context) context.Context {
	settings := maps.Clone(s.ddl)
	settings[CommentSetting] = s.Marker("", "", 0)
	// A profile with data_type_default_nullable makes every column Nullable, which
	// LowCardinality and the sorting key refuse.
	settings["data_type_default_nullable"] = 0
	if s.cfg.Replicated {
		// The state tables keep one Keeper path for every shard: the path the database
		// chooses is one per shard, and another shard would see no journal.
		settings["database_replicated_allow_replicated_engine_arguments"] = 1
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}

// insertQuorum returns the insert_quorum of state writes (0: off). The default, the
// number of replicas of the versions table (a majority of them in a Replicated
// database, which keeps working with a replica down), is read once from
// system.replicas: a table that is not replicated (or does not exist yet) gives 0.
func (s *Store) insertQuorum(ctx context.Context) (int, error) {
	switch {
	case !s.cluster() || s.cfg.InsertQuorum < 0:
		return 0, nil
	case s.cfg.InsertQuorum > 0:
		return s.cfg.InsertQuorum, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resolved {
		return s.quorum, nil
	}
	var n uint8
	err := s.db.QueryRowContext(ctx, "SELECT total_replicas FROM system.replicas "+
		"WHERE database = currentDatabase() AND table = ?", s.cfg.Tables.Versions).Scan(&n)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil // not created yet: no reads or writes need the quorum
	case err != nil:
		return 0, fmt.Errorf("read replicas of %s: %w", s.cfg.Tables.Versions, err)
	}
	s.quorum, s.resolved = int(n), true
	if s.cfg.Replicated {
		s.quorum = int(n)/2 + 1
	}

	return s.quorum, nil
}

// writeContext carries the settings of state writes: synchronous (async_insert = 0)
// and every insert a new event:
// replicated tables would otherwise drop a row identical to an earlier one (e.g.
// executed → rollback → executed), because insert
// deduplication hashes the block as sent, before the event_at / applied_at defaults.
// A unique insert_deduplication_token disables that on every version (in 26.x
// insert_deduplicate = 0 alone no longer does: deduplicate_insert supersedes it).
func (s *Store) writeContext(ctx context.Context) (context.Context, error) {
	quorum, err := s.insertQuorum(ctx)
	if err != nil {
		return nil, err
	}
	settings := make(clickhouse.Settings, len(s.cfg.Settings)+4)
	for k, v := range s.cfg.Settings {
		settings[k] = v
	}
	settings["insert_deduplication_token"] = rand.Text()
	// Synchronous: 26.8 inserts asynchronously by default, and with a replica not
	// fetching an asynchronous insert waited 120 s and failed though the row came later.
	settings["async_insert"] = 0
	settings[CommentSetting] = s.Marker("", "", 0)
	if quorum > 0 {
		settings["insert_quorum"] = quorum
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings)), nil
}

// readContext carries the settings of state reads: with a write quorum, reads see
// every quorum write regardless of the replica they hit.
func (s *Store) readContext(ctx context.Context) (context.Context, error) {
	quorum, err := s.insertQuorum(ctx)
	if err != nil || quorum == 0 {
		return ctx, err
	}

	settings := clickhouse.Settings{"select_sequential_consistency": 1}

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings)), nil
}

type column struct{ name, typ string }

var versionColumns = []column{
	{"module", "String"},
	{"version", "Int64"},
	{"action", "LowCardinality(String)"},
	{"file", "String"},
	{"checksum", "String"},
	{"content", "String"},
	{"error", "String"},
	{"event_at", "DateTime64(6) DEFAULT now64(6)"},
	{"duration_ms", "UInt64"},
	{"applied_by", "String"},
	{"tool_version", "String"},
	{"alias", "Nullable(String)"},
	{"run_id", "String"},
}

// Exists reports whether the versions table exists.
func (s *Store) Exists(ctx context.Context) (bool, error) {
	found, err := ExistingTables(ctx, s.db, []string{s.cfg.Tables.Versions})
	if err != nil {
		return false, err
	}

	return found[s.cfg.Tables.Versions], nil
}

// ExistingTables returns which of the names exist in the connection database.
func ExistingTables(ctx context.Context, db Conn, names []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(names) == 0 {
		return out, nil
	}
	out, err := chsql.Set(ctx, db,
		"SELECT name FROM system.tables WHERE database = currentDatabase() AND has(?, name)", names)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	return out, nil
}

// Ensure creates the versions table and adds missing columns (additive evolution).
func (s *Store) Ensure(ctx context.Context) error {
	return s.ensureTable(ctx, s.cfg.Tables.Versions, versionColumns, "module, version, event_at")
}

func (s *Store) ensureTable(ctx context.Context, table string, cols []column, orderBy string) error {
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = "    " + sqlfile.QuoteName(c.name) + " " + c.typ
	}
	engine := strings.ReplaceAll(s.cfg.Engine, "{table}", table)
	q := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s%s\n(\n%s\n)\nENGINE = %s\nORDER BY (%s)",
		sqlfile.QuoteName(table), s.onCluster(), strings.Join(defs, ",\n"), engine, orderBy)
	if !s.everywhere(ctx, table) {
		if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
			return fmt.Errorf("create %s: %w", table, err)
		}
	}

	have, err := s.columns(ctx, table)
	if err != nil {
		return err
	}
	for _, c := range cols {
		if have[c.name] {
			continue
		}
		q := fmt.Sprintf("ALTER TABLE %s%s ADD COLUMN IF NOT EXISTS %s %s",
			sqlfile.QuoteName(table), s.onCluster(), sqlfile.QuoteName(c.name), c.typ)
		if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
			return fmt.Errorf("add column %s.%s: %w", table, c.name, err)
		}
	}

	return nil
}

// everywhere reports whether table exists in the database on the server, on every
// replica of the cluster in cluster topology: its CREATE … IF NOT EXISTS can be skipped,
// which saves an ON CLUSTER round trip on every run. Any error is false (the CREATE runs).
// The database is a scalar subquery: the initiator computes it, the replicas do not
// have the connection's database.
func (s *Store) everywhere(ctx context.Context, table string) bool {
	q := `SELECT count() = 1 FROM system.tables WHERE database = currentDatabase() AND name = ?`
	args := []any{table}
	if s.cluster() {
		q = `SELECT (SELECT count() FROM clusterAllReplicas(?, system.tables)
    WHERE database = (SELECT currentDatabase()) AND name = ?) = (SELECT count() FROM system.clusters WHERE cluster = ?)`
		args = []any{s.cfg.Cluster, table, s.cfg.Cluster}
	}
	var ok bool
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&ok); err != nil {
		return false
	}

	return ok
}

func (s *Store) columns(ctx context.Context, table string) (map[string]bool, error) {
	out, err := chsql.Set(ctx, s.db,
		"SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?", table)
	if err != nil {
		return nil, fmt.Errorf("list columns of %s: %w", table, err)
	}

	return out, nil
}

func (s *Store) onCluster() string {
	if !s.cluster() || s.cfg.Replicated {
		return ""
	}

	return " ON CLUSTER " + sqlfile.QuoteString(s.cfg.Cluster)
}

// placeholders returns "(?, ?, ...)" with n placeholders.
func placeholders(n int) string {
	return "(" + strings.TrimSuffix(strings.Repeat("?, ", n), ", ") + ")"
}
