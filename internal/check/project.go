// Package check runs the checks of a project's CI (`modhouse check`): Project runs them
// in order, Consistency is its second step (also `modhouse check consistency`). It reads
// no modhouse state of another database.
package check

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/modtest"
	"github.com/gchernikov/modhouse/internal/server"
)

// Project runs the checks of a project's CI (docs/DESIGN.md, "Check zones"; modhouse
// check) in order: lint with the base revision, Consistency (the proof of schema/), a
// fresh install into a scratch database, and the tests of the modules there (smoke,
// contracts, scenarios, layer dependencies). A step runs only when the steps before it
// passed: the tests run on a proven schema only.
// It reads no modhouse state of another database.
type Project struct {
	// Base and Head hold the modules at the base revision and now.
	Base, Head fs.FS
	// Options are the Engine options of the project.
	Options []engine.Option
	// Modules selects modules (with their dependencies); empty = all.
	Modules []string
	// SkipTags skips schema objects with these tags and what references them.
	SkipTags []string
	// NewDatabase creates the scratch databases: one for the install and the tests, two
	// for Consistency.
	NewDatabase NewDatabase
	// HTTP is the HTTP interface of the server for the scenarios and the tests of
	// migrations.
	HTTP *modtest.HTTP
	// Timeout limits the tests of one module; zero means modtest.DefaultTimeout.
	Timeout time.Duration
}

// Steps of Project, in order.
const (
	StepLint        = "lint"
	StepConsistency = "consistency"
	StepInstall     = "install"
	StepTest        = "test"
)

// Status is the outcome of a step.
type Status string

// Statuses of a step, from the best to the worst.
const (
	StatusOK = Status("ok")
	// StatusNotRun: a step before it did not pass.
	StatusNotRun = Status("not_run")
	// StatusFailed: the step ran and found problems of the project (findings).
	StatusFailed = Status("failed")
	// StatusError: the step could not run to its end.
	StatusError = Status("error")
)

// ProjectReport is the result of Project: one step per check, in order.
type ProjectReport struct {
	Checks []Step `json:"checks"`
}

// Step is the result of one check of Project; the report of the check that ran is set.
type Step struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	// Error is why the step stopped (StatusError) or failed: its error, or the verdict of
	// its report.
	Error       *server.ErrorInfo `json:"error,omitempty"`
	err         error
	Lint        *engine.ValidationReport `json:"lint,omitempty"`
	Install     *InstallReport           `json:"install,omitempty"`
	Tests       *modtest.Report          `json:"tests,omitempty"`
	Consistency *ConsistencyReport       `json:"consistency,omitempty"`
}

// InstallReport is the result of the install step.
type InstallReport struct {
	// Plan is what the install did.
	Plan *engine.Plan `json:"plan"`
	// Settings are the settings of the session that differ from their defaults and are
	// not of tier Production (name = value (tier)): the features the schema got from the
	// profile of the test server, which production needs too. Empty when the server does
	// not report tiers.
	Settings []string `json:"settings,omitempty"`
}

// The verdicts of the steps that fail by their report (docs/spec/OUTPUT.md, "Error codes"):
// the error of modhouse check and of the command of the step.
var (
	ErrLintFailed   = errcode.New("lint_failed", "lint found errors")
	ErrTestsFailed  = errcode.New("tests_failed", "tests failed")
	ErrInconsistent = errcode.New("inconsistent", "schema and migrations are not consistent")
)

// err returns the error of the step that did not pass, nil when every step passed (the
// steps after it do not run).
func (r *ProjectReport) err() error {
	for _, s := range r.Checks {
		if s.err != nil {
			return s.err
		}
	}

	return nil
}

// Check runs the steps. The problems of the project are in the report; the error is the
// error of the step that did not pass (a verdict, ErrLintFailed, for a step that failed
// by its report), joined with a scratch database that could not be dropped.
func (p *Project) Check(ctx context.Context) (*ProjectReport, error) {
	if p.NewDatabase == nil {
		return nil, ErrNoScratch
	}
	rep := &ProjectReport{Checks: []Step{
		{Name: StepLint}, {Name: StepConsistency}, {Name: StepInstall}, {Name: StepTest},
	}}
	lint, consistency, install, test := &rep.Checks[0], &rep.Checks[1], &rep.Checks[2], &rep.Checks[3]

	// The tests run only on a proven schema, so that a failure names its real cause.
	if p.lint(ctx, lint); lint.Status != StatusOK {
		return rep.notRun(), rep.err()
	}
	if p.consistency(ctx, consistency); consistency.Status != StatusOK {
		return rep.notRun(), rep.err()
	}
	db, drop, err := p.NewDatabase(ctx)
	if err != nil {
		install.fail(err)

		return rep.notRun(), rep.err()
	}
	if p.install(ctx, install, db); install.Status == StatusOK {
		p.test(ctx, test, db)
	}

	return rep.notRun(), errors.Join(rep.err(), drop())
}

// notRun marks the steps that did not run (a step before them did not pass).
func (r *ProjectReport) notRun() *ProjectReport {
	for i := range r.Checks {
		if r.Checks[i].Status == "" {
			r.Checks[i].Status = StatusNotRun
		}
	}

	return r
}

// fail records the error of a step: a finding (server.IsFinding) fails it, another
// error stops it.
func (s *Step) fail(err error) {
	s.Status, s.Error, s.err = StatusError, server.Describe(err), err
	if server.IsFinding(err) {
		s.Status = StatusFailed
	}
}

func (p *Project) runOptions() []engine.RunOption {
	opts := []engine.RunOption{engine.Modules(p.Modules...), engine.SkipTags(p.SkipTags...)}

	return opts
}

func (p *Project) lint(ctx context.Context, s *Step) {
	eng, err := engine.New(nil, p.Head, p.Options...)
	if err != nil {
		s.fail(err)

		return
	}
	rep, err := eng.Lint(ctx, append(p.runOptions(), engine.BaseFS(p.Base))...)
	if err != nil {
		s.fail(err)

		return
	}
	s.Lint, s.Status = rep, StatusOK
	if !rep.OK() {
		s.fail(fmt.Errorf("%w: %d error(s)", ErrLintFailed, rep.Errors()))
	}
}

// install installs Head into db as production would (plan, state, lock, verify), with
// the database variable pointing at db.
func (p *Project) install(ctx context.Context, s *Step, db *sql.DB) {
	eng, err := engine.New(db, p.Head, p.Options...)
	if err != nil {
		s.fail(err)

		return
	}
	if eng, err = eng.ForScratch(ctx); err != nil {
		s.fail(err)

		return
	}
	plan, err := eng.Install(ctx, p.runOptions()...)
	if err != nil {
		s.fail(fmt.Errorf("install into a scratch database: %w", err))

		return
	}
	s.Install, s.Status = &InstallReport{Plan: plan, Settings: nonProductionSettings(ctx, db)}, StatusOK
}

// test runs the tests of the modules on db, scenarios included (a scratch database), with
// what the contracts read: a consumer query reads its module and its dependencies, and
// rule public_tested.
func (p *Project) test(ctx context.Context, s *Step, db *sql.DB) {
	suite := &modtest.Suite{
		DB: db, FS: p.Head, Options: p.Options, Modules: p.Modules, SkipTags: p.SkipTags,
		TestEnvironment: true, Timeout: p.Timeout, HTTP: p.HTTP, Reads: true,
	}
	rep, err := suite.Execute(ctx)
	s.Tests = rep
	if err != nil {
		s.fail(err)

		return
	}
	s.Status = StatusOK
	if !rep.OK() {
		s.fail(ErrTestsFailed)
	}
}

func (p *Project) consistency(ctx context.Context, s *Step) {
	c := &Consistency{
		Base: p.Base, Head: p.Head, Options: p.Options, Modules: p.Modules, SkipTags: p.SkipTags,
		NewDatabase: p.NewDatabase, HTTP: p.HTTP,
	}
	rep, err := c.Check(ctx)
	if err != nil {
		s.fail(err)

		return
	}
	s.Consistency, s.Status = rep, StatusOK
	if err := rep.Err(); err != nil {
		s.fail(err)
	}
}

// nonProductionSettings lists the settings of the session on db that differ from their
// defaults and are not of tier Production; nothing when the server has no tiers.
func nonProductionSettings(ctx context.Context, db *sql.DB) []string {
	rows, err := db.QueryContext(ctx, "SELECT name, value, toString(tier) FROM system.settings "+
		"WHERE changed AND toString(tier) != 'Production' ORDER BY name")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, value, tier string
		if err := rows.Scan(&name, &value, &tier); err != nil {
			return nil
		}
		out = append(out, fmt.Sprintf("%s = %s (%s)", name, value, tier))
	}
	if rows.Err() != nil {
		return nil
	}

	return out
}
