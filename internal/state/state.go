// Package state reads and writes the state tables (docs/spec/STATE_TABLES.md): the
// event journal of migration versions, the history of repeatables and the Keeper lock.
//
// Rows of the journal and of the repeatable history are only ever inserted.
package state

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Tables are the names of the state tables.
type Tables struct {
	Versions    string
	Repeatables string
	Lock        string
}

// DefaultTables returns the default state table names.
func DefaultTables() Tables {
	return Tables{Versions: "modhouse_versions", Repeatables: "modhouse_repeatables", Lock: "modhouse_lock"}
}

// Config configures a Store.
type Config struct {
	Tables Tables
	// Cluster is the cluster of ON CLUSTER for state DDL; "" in single topology.
	Cluster string
	// Engine of the state tables; "{table}" is replaced with the table name.
	Engine string
	// InsertQuorum of state writes; 0 disables it.
	InsertQuorum int
	// Settings are added to state writes and DDL (and to user SQL, see DDLSettings).
	Settings map[string]string
	// AppliedBy and ToolVersion are recorded with every row.
	AppliedBy   string
	ToolVersion string
}

// Conn is the subset of *sql.DB, *sql.Conn and *sql.Tx used by the store (the same
// shape as goose's database.DBTxConn).
type Conn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store reads and writes the state tables of the connection database.
type Store struct {
	db  *sql.DB
	cfg Config
}

// New returns a Store.
func New(db *sql.DB, cfg Config) *Store {
	if cfg.Tables == (Tables{}) {
		cfg.Tables = DefaultTables()
	}

	return &Store{db: db, cfg: cfg}
}

// Tables returns the state table names.
func (s *Store) Tables() Tables { return s.cfg.Tables }

// OutputModeSetting is the setting modhouse fixes to 'throw' on a cluster, so that an
// ON CLUSTER statement is done only when every host has executed it.
const OutputModeSetting = "distributed_ddl_output_mode"

// ErrOutputModeOverride is returned when the settings try to change the DDL output mode.
var ErrOutputModeOverride = errors.New(OutputModeSetting + " is fixed to 'throw' and cannot be overridden")

// DDLSettings returns the per-query settings for DDL and user SQL: the configured
// settings plus, on a cluster, distributed_ddl_output_mode = 'throw'.
func DDLSettings(cluster bool, settings map[string]string) (clickhouse.Settings, error) {
	out := make(clickhouse.Settings, len(settings)+1)
	for k, v := range settings {
		if k == OutputModeSetting && v != "throw" {
			return nil, ErrOutputModeOverride
		}
		out[k] = v
	}
	if cluster {
		out[OutputModeSetting] = "throw"
	}

	return out, nil
}

func (s *Store) cluster() bool { return s.cfg.Cluster != "" }

// ddlContext carries the settings of state DDL.
func (s *Store) ddlContext(ctx context.Context) context.Context {
	settings, err := DDLSettings(s.cluster(), s.cfg.Settings)
	if err != nil {
		// Rejected when the Engine is created; keep only the safe part here.
		settings = clickhouse.Settings{OutputModeSetting: "throw"}
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}

// writeContext carries the settings of state writes. Every insert is a new event:
// replicated tables would otherwise drop a row identical to an earlier one (e.g.
// executed → rollback → executed, or a repeatable checksum A → B → A), because insert
// deduplication hashes the block as sent, before the event_at / applied_at defaults.
// A unique insert_deduplication_token disables that on every version (in 26.x
// insert_deduplicate = 0 alone no longer does: deduplicate_insert supersedes it).
func (s *Store) writeContext(ctx context.Context) context.Context {
	settings := make(clickhouse.Settings, len(s.cfg.Settings)+2)
	for k, v := range s.cfg.Settings {
		settings[k] = v
	}
	settings["insert_deduplication_token"] = rand.Text()
	if s.cfg.InsertQuorum > 0 {
		settings["insert_quorum"] = s.cfg.InsertQuorum
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}

// readContext carries the settings of state reads: with a write quorum, reads see
// every quorum write regardless of the replica they hit.
func (s *Store) readContext(ctx context.Context) context.Context {
	if !s.cluster() || s.cfg.InsertQuorum <= 0 {
		return ctx
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"select_sequential_consistency": 1}))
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
}

var repeatableColumns = []column{
	{"module", "String"},
	{"name", "String"},
	{"checksum", "String"},
	{"applied_at", "DateTime64(6) DEFAULT now64(6)"},
	{"applied_by", "String"},
	{"tool_version", "String"},
}

// Exists reports which of the versions and repeatables tables exist.
func (s *Store) Exists(ctx context.Context) (bool, bool, error) {
	found, err := ExistingTables(ctx, s.db, []string{s.cfg.Tables.Versions, s.cfg.Tables.Repeatables})
	if err != nil {
		return false, false, err
	}

	return found[s.cfg.Tables.Versions], found[s.cfg.Tables.Repeatables], nil
}

// ExistingTables returns which of the names exist in the connection database.
func ExistingTables(ctx context.Context, db Conn, names []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(names) == 0 {
		return out, nil
	}
	rows, err := db.QueryContext(ctx,
		"SELECT name FROM system.tables WHERE database = currentDatabase() AND has(?, name)", names)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}

	return out, rows.Err()
}

// Ensure creates the versions and repeatables tables and adds missing columns
// (additive evolution).
func (s *Store) Ensure(ctx context.Context) error {
	if err := s.ensureTable(ctx, s.cfg.Tables.Versions, versionColumns, "module, version, event_at"); err != nil {
		return err
	}

	return s.ensureTable(ctx, s.cfg.Tables.Repeatables, repeatableColumns, "module, name, applied_at")
}

func (s *Store) ensureTable(ctx context.Context, table string, cols []column, orderBy string) error {
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = "    " + quote(c.name) + " " + c.typ
	}
	engine := strings.ReplaceAll(s.cfg.Engine, "{table}", table)
	q := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s%s\n(\n%s\n)\nENGINE = %s\nORDER BY (%s)",
		quote(table), s.onCluster(), strings.Join(defs, ",\n"), engine, orderBy)
	if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
		return fmt.Errorf("create %s: %w", table, err)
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
			quote(table), s.onCluster(), quote(c.name), c.typ)
		if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
			return fmt.Errorf("add column %s.%s: %w", table, c.name, err)
		}
	}

	return nil
}

func (s *Store) columns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?", table)
	if err != nil {
		return nil, fmt.Errorf("list columns of %s: %w", table, err)
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}

	return out, rows.Err()
}

func (s *Store) onCluster() string {
	if !s.cluster() {
		return ""
	}

	return " ON CLUSTER " + quoteString(s.cfg.Cluster)
}

// quote returns a backquoted identifier.
func quote(name string) string {
	return "`" + strings.ReplaceAll(strings.ReplaceAll(name, `\`, `\\`), "`", "\\`") + "`"
}

// quoteString returns a single-quoted string literal.
func quoteString(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", `\'`) + "'"
}

// placeholders returns "(?, ?, ...)" with n placeholders.
func placeholders(n int) string {
	return "(" + strings.TrimSuffix(strings.Repeat("?, ", n), ", ") + ")"
}
