package config

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// ErrNoConnection is returned by Open when neither a DSN nor hosts are configured.
var ErrNoConnection = errcode.New("config_invalid",
	"no connection: set connection in modhouse.yaml, --dsn or MODHOUSE_DSN")

// ErrHTTPDSN refuses a DSN over HTTP or HTTPS (docs/spec/CONFIG.md, "connection"): over
// HTTP the driver reports no error of ON CLUSTER on another host, and a canceled query
// goes on running on the server.
var ErrHTTPDSN = fmt.Errorf("%w: connection.dsn: HTTP and HTTPS are not supported: modhouse changes the "+
	"database over the native protocol (clickhouse://host:9000, or port 9440 with secure=true); over HTTP a "+
	"failure of ON CLUSTER on another host is not reported and a canceled query keeps running", ErrInvalid)

// DefaultDialTimeout bounds connect + ping.
const DefaultDialTimeout = 5 * time.Second

// StateTables returns the names of the state tables of the config (state.*_table).
func (c *Config) StateTables() engine.StateTables {
	return engine.StateTables{Versions: c.State.VersionsTable, Lock: c.State.LockTable}
}

// Options returns the engine options of the config: topology, state tables, policies, groups,
// disabled rules, vars, adopt, dump, lock, graph, rollback and the name of a root module.
func (c *Config) Options() []engine.Option {
	opts := []engine.Option{
		engine.WithTopology(c.topology()),
		engine.WithStateTables(c.StateTables()),
		engine.WithVars(engine.Vars(c.Vars)),
		engine.WithAllowRollback(c.AllowRollback),
		engine.WithAdopt(c.adopt()),
		engine.WithParallel(c.Install.Parallel),
		engine.WithDump(c.dump()),
		engine.WithLock(c.lock()),
		engine.WithNaming(c.Naming.Patterns()),
		engine.WithLayers(c.Layers.Model()),
		engine.WithGraph(engine.GraphConfig{
			PassiveEngines: c.Graph.PassiveEngines, StreamingEngines: c.Graph.StreamingEngines, Opaque: c.Graph.Opaque,
		}),
	}
	if abs, err := filepath.Abs(c.ModulesPath()); err == nil {
		opts = append(opts, engine.WithRootModuleName(filepath.Base(abs)))
	}
	for _, p := range c.Policies {
		opts = append(opts, engine.WithPolicies(engine.Policy{
			Match:    engine.Selector{Kind: p.Match.Kind, Engine: p.Match.Engine},
			Replicas: engine.Replicas(p.Replicas), Allow: p.Allow, Tags: p.Tags,
		}))
	}
	for _, dir := range slices.Sorted(maps.Keys(c.Groups)) {
		opts = append(opts, engine.WithGroups(engine.Group{Path: dir, Tags: c.Groups[dir].Tags}))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Rules)) {
		r := c.Rules[name]
		if r.Level != "" {
			opts = append(opts, engine.WithRuleLevel(name, engine.RuleLevel(r.Level)))
		}
		if len(r.Params) > 0 {
			opts = append(opts, engine.WithRuleParams(name, r.Params))
		}
	}

	return opts
}

func (c *Config) topology() engine.Topology {
	t := engine.Topology{
		StateEngine: c.Topology.StateEngine, Settings: c.Topology.Settings, DDLQueuePath: c.Topology.DDLQueuePath,
	}
	switch q := c.Topology.InsertQuorum; {
	case q == nil:
	case *q == 0:
		t.InsertQuorum = engine.NoInsertQuorum
	default:
		t.InsertQuorum = *q
	}
	if c.Topology.Mode == ModeCluster || c.Topology.Mode == ModeReplicated {
		t.Cluster = c.Topology.Cluster
	}
	t.Replicated = c.Topology.Mode == ModeReplicated

	return t
}

func (c *Config) adopt() engine.AdoptConfig {
	a := engine.AdoptConfig{
		Auto: c.Adopt.Auto, Previous: c.Adopt.Previous,
	}
	for _, p := range c.Adopt.Preconditions {
		a.Preconditions = append(a.Preconditions, engine.Precondition{Name: p.Name, Query: p.Query})
	}

	return a
}

func (c *Config) dump() engine.DumpConfig {
	d := engine.DumpConfig{
		DatabaseVar: c.Dump.DatabaseVar, ReplicatedArgs: c.Dump.ReplicatedArgs,
	}
	for _, r := range c.Dump.Replace {
		d.Replace = append(d.Replace, engine.ReplaceRule{Pattern: r.Pattern, Replacement: r.Replacement})
	}

	return d
}

func (c *Config) lock() engine.LockConfig {
	mode := engine.LockAuto
	switch c.Lock.Enabled {
	case LockTrue:
		mode = engine.LockOn
	case LockFalse:
		mode = engine.LockOff
	}

	return engine.LockConfig{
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
			return nil, fmt.Errorf("%w: connection.dsn: %w", ErrInvalid, dsnError(err))
		}
		if o.Protocol == clickhouse.HTTP {
			return nil, ErrHTTPDSN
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

var errDSNEscape = errcode.New("config_invalid", "not a URL: invalid percent-encoding")

// dsnError is an error of parsing a DSN without the DSN: url.Parse repeats the whole URL,
// the password included, and an invalid escape repeats a piece of it.
func dsnError(err error) error {
	var uerr *url.Error
	if !errors.As(err, &uerr) {
		return err
	}
	var esc url.EscapeError
	if errors.As(uerr.Err, &esc) {
		return errDSNEscape
	}

	return fmt.Errorf("not a URL: %w", uerr.Err)
}

// CheckDSN refuses a DSN over HTTP or HTTPS before any connection (ErrHTTPDSN); other
// errors of the DSN are reported when connecting.
func (c *Connection) CheckDSN() error {
	if c.DSN == "" {
		return nil
	}
	if o, err := clickhouse.ParseDSN(c.DSN); err == nil && o.Protocol == clickhouse.HTTP {
		return ErrHTTPDSN
	}

	return nil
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

		return nil, errcode.Wrap(connectCode(err), fmt.Errorf("connect to ClickHouse %v: %w", o.Addr, err))
	}

	return db, nil
}

// connectCode is the code of an error of connecting: the credentials, the database or
// the access are the config (the server refuses them with 516, 81, 497); anything else,
// a refused connection or a busy server among them, is worth a retry.
func connectCode(err error) string {
	if chsql.Is(err, chsql.AuthenticationFailed) || chsql.Is(err, chsql.UnknownDatabase) ||
		chsql.Is(err, chsql.AccessDenied) {
		return "config_invalid"
	}

	return "database_unavailable"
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
