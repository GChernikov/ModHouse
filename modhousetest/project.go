package modhousetest

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"testing"
	"time"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/server"
)

// Project runs the checks of a project's CI (docs/DESIGN.md, "Check zones"; modhouse
// check) in order: validate with the base revision, a fresh install into a scratch
// database, the tests of the modules there (smoke, contracts, scenarios, layer
// dependencies), and Consistency. A step runs only when the steps before it passed.
// It reads no modhouse state of another database.
type Project struct {
	// Base and Head hold the modules at the base revision and now.
	Base, Head fs.FS
	// Options are the Engine options of the project.
	Options []modhouse.Option
	// Modules selects modules (with their dependencies); empty = all.
	Modules []string
	// SkipTags skips schema objects with these tags and what references them.
	SkipTags []string
	// NewDatabase creates the scratch databases: one for the install and the tests, two
	// for Consistency.
	NewDatabase NewDatabase
	// HTTP is the HTTP interface of the server for expected_json_file checks; its
	// Database is the scratch database.
	HTTP *HTTP
	// Timeout limits the tests of one module; zero means DefaultTimeout.
	Timeout time.Duration
}

// Steps of Project, in order.
const (
	StepValidate    = "validate"
	StepInstall     = "install"
	StepTest        = "test"
	StepConsistency = "consistency"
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
	Steps []Step `json:"steps"`
}

// Step is the result of one check of Project; the report of the check that ran is set.
type Step struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	// Error is why the step stopped (StatusError) or failed without a report of its own.
	Error string `json:"error,omitempty"`
	// Hint explains an error of the server by its code.
	Hint        string                     `json:"hint,omitempty"`
	Validation  *modhouse.ValidationReport `json:"validation,omitempty"`
	Install     *InstallReport             `json:"install,omitempty"`
	Tests       *Report                    `json:"tests,omitempty"`
	Consistency *ConsistencyReport         `json:"consistency,omitempty"`
}

// InstallReport is the result of the install step.
type InstallReport struct {
	// Plan is what the install did.
	Plan *modhouse.Plan `json:"plan"`
	// Settings are the settings of the session that differ from their defaults and are
	// not of tier Production (name = value (tier)): the features the schema got from the
	// profile of the test server, which production needs too. Empty when the server does
	// not report tiers.
	Settings []string `json:"settings,omitempty"`
}

// OK reports whether every step passed.
func (r *ProjectReport) OK() bool { return r.Worst() == StatusOK }

// Worst returns the worst status of the steps: StatusError, StatusFailed or StatusOK
// (a step not run follows a worse one).
func (r *ProjectReport) Worst() Status {
	worst := StatusOK
	for _, s := range r.Steps {
		switch s.Status {
		case StatusError:
			return StatusError
		case StatusFailed:
			worst = StatusFailed
		case StatusOK, StatusNotRun:
		}
	}

	return worst
}

// Check runs the steps. Problems of the project are in the report; an error means a
// scratch database could not be dropped, or Project is not usable (no NewDatabase).
func (p *Project) Check(ctx context.Context) (*ProjectReport, error) {
	if p.NewDatabase == nil {
		return nil, ErrNoScratch
	}
	rep := &ProjectReport{Steps: []Step{
		{Name: StepValidate}, {Name: StepInstall}, {Name: StepTest}, {Name: StepConsistency},
	}}
	validate, install, test, consistency := &rep.Steps[0], &rep.Steps[1], &rep.Steps[2], &rep.Steps[3]

	if p.validate(ctx, validate); validate.Status != StatusOK {
		return rep.notRun(), nil
	}
	db, drop, err := p.NewDatabase(ctx)
	if err != nil {
		install.fail(err)

		return rep.notRun(), nil
	}
	if p.install(ctx, install, db); install.Status == StatusOK {
		p.test(ctx, test, db)
	}
	dropErr := drop()
	if test.Status == StatusOK {
		p.consistency(ctx, consistency)
	}

	return rep.notRun(), dropErr
}

// notRun marks the steps that did not run (a step before them did not pass).
func (r *ProjectReport) notRun() *ProjectReport {
	for i := range r.Steps {
		if r.Steps[i].Status == "" {
			r.Steps[i].Status = StatusNotRun
		}
	}

	return r
}

// RunProject runs Project inside a Go test: every step is a subtest, with the modules and
// cases of the tests and the modules of the consistency check as subtests of their step.
func RunProject(t *testing.T, p *Project) {
	t.Helper()
	rep, err := p.Check(t.Context())
	if err != nil {
		t.Error(err)
	}
	if rep == nil {
		return
	}
	for _, s := range rep.Steps {
		t.Run(s.Name, func(t *testing.T) {
			switch {
			case s.Status == StatusNotRun:
				t.Skip("a step before it did not pass")
			case s.Tests != nil:
				s.Tests.subtests(t)
			case s.Consistency != nil:
				s.Consistency.subtests(t)
			case s.Validation != nil:
				for _, v := range s.Validation.Violations {
					t.Error(v.String())
				}
			}
			if s.Error != "" {
				t.Error(s.Error + hintLine(s.Hint))
			}
		})
	}
}

func hintLine(hint string) string {
	if hint == "" {
		return ""
	}

	return "\nhint: " + hint
}

// fail records the error of a step: a finding (modhouse.IsFinding) fails it, another
// error stops it.
func (s *Step) fail(err error) {
	s.Status, s.Error, s.Hint = StatusError, err.Error(), server.Explain(err)
	if modhouse.IsFinding(err) {
		s.Status = StatusFailed
	}
}

func (p *Project) runOptions() []modhouse.RunOption {
	opts := []modhouse.RunOption{modhouse.Modules(p.Modules...), modhouse.SkipTags(p.SkipTags...)}

	return opts
}

func (p *Project) validate(ctx context.Context, s *Step) {
	eng, err := modhouse.New(nil, p.Head, p.Options...)
	if err != nil {
		s.fail(err)

		return
	}
	rep, err := eng.Validate(ctx, append(p.runOptions(), modhouse.BaseFS(p.Base))...)
	if err != nil {
		s.fail(err)

		return
	}
	s.Validation, s.Status = rep, StatusOK
	if !rep.OK() {
		s.Status = StatusFailed
	}
}

// install installs Head into db as production would (plan, state, lock, verify), with
// the database variable pointing at db.
func (p *Project) install(ctx context.Context, s *Step, db *sql.DB) {
	eng, err := modhouse.New(db, p.Head, p.Options...)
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

// test runs the tests of the modules on db, scenarios included (a scratch database).
func (p *Project) test(ctx context.Context, s *Step, db *sql.DB) {
	suite := &Suite{
		DB: db, FS: p.Head, Options: p.Options, Modules: p.Modules, SkipTags: p.SkipTags,
		TestEnvironment: true, Timeout: p.Timeout,
	}
	if p.HTTP != nil {
		h := *p.HTTP
		h.Database = "" // the database of db
		suite.HTTP = &h
	}
	rep, err := suite.Execute(ctx)
	s.Tests = rep
	if err != nil {
		s.fail(err)

		return
	}
	s.Status = StatusOK
	if !rep.OK() {
		s.Status = StatusFailed
	}
}

func (p *Project) consistency(ctx context.Context, s *Step) {
	c := &Consistency{
		Base: p.Base, Head: p.Head, Options: p.Options, Modules: p.Modules, SkipTags: p.SkipTags,
		NewDatabase: p.NewDatabase,
	}
	rep, err := c.Check(ctx)
	if err != nil {
		s.fail(err)

		return
	}
	s.Consistency, s.Status = rep, StatusOK
	if !rep.OK() {
		s.Status = StatusFailed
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
