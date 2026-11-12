package config

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse"
)

// ErrNoConnection is returned by Open when neither a DSN nor hosts are configured.
var ErrNoConnection = errors.New("no connection: set connection in modhouse.yaml, --dsn or MODHOUSE_DSN")

// DefaultDialTimeout bounds connect + ping.
const DefaultDialTimeout = 5 * time.Second

// StateTables returns the names of the state tables of the config (state.*_table).
func (c *Config) StateTables() modhouse.StateTables {
	return modhouse.StateTables{
		Versions: c.State.VersionsTable, Repeatables: c.State.RepeatableTable, Lock: c.State.LockTable,
	}
}

// Options returns the engine options of the config: topology, state tables, policies, groups,
// disabled rules, vars, adopt, dump, lock, graph, rollback and the name of a root module.
func (c *Config) Options() []modhouse.Option {
	opts := []modhouse.Option{
		modhouse.WithTopology(c.topology()),
		modhouse.WithStateTables(c.StateTables()),
		modhouse.WithVars(modhouse.Vars(c.Vars)),
		modhouse.WithAllowRollback(c.AllowRollback),
		modhouse.WithAdopt(c.adopt()),
		modhouse.WithDump(c.dump()),
		modhouse.WithLock(c.lock()),
		modhouse.WithNaming(c.Naming),
		modhouse.WithGraph(modhouse.GraphConfig{
			PassiveEngines: c.Graph.PassiveEngines, StreamingEngines: c.Graph.StreamingEngines, Opaque: c.Graph.Opaque,
		}),
	}
	if abs, err := filepath.Abs(c.ModulesPath()); err == nil {
		opts = append(opts, modhouse.WithRootModuleName(filepath.Base(abs)))
	}
	for _, p := range c.Policies {
		opts = append(opts, modhouse.WithPolicies(modhouse.Policy{
			Match:    modhouse.Selector{Kind: p.Match.Kind, Engine: p.Match.Engine},
			Replicas: modhouse.Replicas(p.Replicas), Exempt: p.Exempt, Tags: p.Tags,
		}))
	}
	for _, dir := range slices.Sorted(maps.Keys(c.Groups)) {
		opts = append(opts, modhouse.WithGroups(modhouse.Group{Path: dir, Tags: c.Groups[dir].Tags}))
	}
	var disabled []string
	for name, r := range c.Rules {
		if r.Enabled != nil && !*r.Enabled {
			disabled = append(disabled, name)
		}
	}

	return append(opts, modhouse.DisableRules(disabled...))
}

func (c *Config) topology() modhouse.Topology {
	t := modhouse.Topology{
		StateEngine: c.Topology.StateEngine, Settings: c.Topology.Settings, DDLQueuePath: c.Topology.DDLQueuePath,
	}
	switch q := c.Topology.InsertQuorum; {
	case q == nil:
	case *q == 0:
		t.InsertQuorum = modhouse.NoInsertQuorum
	default:
		t.InsertQuorum = *q
	}
	if c.Topology.Mode == ModeCluster {
		t.Cluster = c.Topology.Cluster
	}

	return t
}

func (c *Config) adopt() modhouse.AdoptConfig {
	a := modhouse.AdoptConfig{Auto: c.Adopt.Auto, ApplyRepeatables: c.Adopt.ApplyRepeatables}
	for _, p := range c.Adopt.Preconditions {
		a.Preconditions = append(a.Preconditions, modhouse.Precondition{Name: p.Name, Query: p.Query})
	}

	return a
}

func (c *Config) dump() modhouse.DumpConfig {
	d := modhouse.DumpConfig{
		DatabaseVar: c.Dump.DatabaseVar, ReplicatedArgs: c.Dump.ReplicatedArgs,
	}
	for _, r := range c.Dump.Replace {
		d.Replace = append(d.Replace, modhouse.ReplaceRule{Pattern: r.Pattern, Replacement: r.Replacement})
	}

	return d
}

func (c *Config) lock() modhouse.LockConfig {
	mode := modhouse.LockAuto
	switch c.Lock.Enabled {
	case LockTrue:
		mode = modhouse.LockOn
	case LockFalse:
		mode = modhouse.LockOff
	}

	return modhouse.LockConfig{
		Mode: mode, TTL: time.Duration(c.Lock.TTL), Timeout: time.Duration(c.Lock.Timeout),
		KeeperPathPrefix: c.Lock.KeeperPathPrefix,
	}
}

// ClickHouseOptions returns the driver options of the connection section; database,
// when not empty, replaces the configured database.
func (c *Connection) ClickHouseOptions(database string) (*clickhouse.Options, error) {
	var o *clickhouse.Options
	switch {
	case c.DSN != "":
		var err error
		if o, err = clickhouse.ParseDSN(c.DSN); err != nil {
			return nil, fmt.Errorf("connection.dsn: %w", err)
		}
	case len(c.Hosts) > 0:
		o = &clickhouse.Options{
			Addr: c.Hosts,
			Auth: clickhouse.Auth{Database: c.Database, Username: c.User, Password: c.Password},
		}
		if c.Secure {
			o.TLS = &tls.Config{InsecureSkipVerify: c.TLSSkipVerify} //nolint:gosec // opt-in by config
		}
	default:
		return nil, ErrNoConnection
	}
	if len(c.Settings) > 0 && o.Settings == nil {
		o.Settings = clickhouse.Settings{}
	}
	for k, v := range c.Settings {
		o.Settings[k] = v
	}
	o.DialTimeout = time.Duration(c.DialTimeout)
	if o.DialTimeout == 0 {
		o.DialTimeout = DefaultDialTimeout
	}
	if database != "" {
		o.Auth.Database = database
	}

	return o, nil
}

// Open connects to the configured database (or to database when not empty) and pings
// it within dial_timeout.
func (c *Connection) Open(ctx context.Context, database string) (*sql.DB, error) {
	o, err := c.ClickHouseOptions(database)
	if err != nil {
		return nil, err
	}
	db := clickhouse.OpenDB(o)
	pctx, cancel := context.WithTimeout(ctx, o.DialTimeout)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("connect to ClickHouse %v: %w", o.Addr, err)
	}

	return db, nil
}

// Auth returns the user, password and database of the connection (from the DSN when
// it is set), e.g. for the HTTP interface (http_url).
func (c *Connection) Auth() (clickhouse.Auth, error) {
	o, err := c.ClickHouseOptions("")
	if err != nil {
		return clickhouse.Auth{}, err
	}

	return o.Auth, nil
}
