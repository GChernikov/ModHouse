package cli

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/modtest"
)

func fprintf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// printSQL prints an SQL text indented under its file line.
// shownSQL picks the text printed for a file of a plan: its source, placeholders as
// written, or with --show-values the prepared SQL; nil prints no SQL.
type shownSQL func(sql, source string) string

func printSQL(w io.Writer, sql string) {
	for line := range strings.SplitSeq(strings.TrimRight(sql, "\n"), "\n") {
		fprintf(w, "      %s\n", line)
	}
}

func printViolations(w io.Writer, vs []engine.Violation) {
	for _, v := range vs {
		fprintf(w, "%s\n", v)
	}
}

// printLint prints the violations of lint and their count.
func printLint(w io.Writer, rep *engine.ValidationReport) {
	printViolations(w, rep.Violations)
	for _, n := range rep.Notes {
		fprintf(w, "note: %s\n", n)
	}
	errs := rep.Errors()
	fprintf(w, "%d error(s), %d warning(s) in %d module(s)\n", errs, len(rep.Violations)-errs, len(rep.Modules))
}

// printObjects prints the explained objects of a module (plan --explain).
func printObjects(w io.Writer, objects []*engine.ObjectPlan) {
	for _, o := range objects {
		fprintf(w, "  object %s: %s, %s; %s: %s\n", o.Name, o.Class, o.Why, o.Position, o.Reason)
		for _, to := range slices.Sorted(maps.Keys(o.After)) {
			fprintf(w, "    after %s (%s)\n", to, o.After[to])
		}
	}
}

// aliasNote names the migration in the previous migrator, if it has an alias.
func aliasNote(aliases []string) string {
	switch len(aliases) {
	case 0:
		return ""
	case 1:
		return ", alias " + aliases[0]
	default:
		return fmt.Sprintf(", aliases %s … %s (%d)", aliases[0], aliases[len(aliases)-1], len(aliases))
	}
}

func printPlan(w io.Writer, p *engine.Plan, sql shownSQL) {
	mode := string(p.Mode)
	if p.Adopt {
		mode += ", adopt"
	}
	fprintf(w, "mode: %s\n", mode)
	for _, m := range p.Modules {
		for _, wf := range m.AppliedWithoutFile {
			fprintf(w, "%s: warning: %s\n", m.Name, withoutFileText(wf))
		}
	}
	if p.Empty() {
		fprintf(w, "nothing to do\n")
	} else {
		printModules(w, p, sql)
	}
	if n := p.AfterTarget(); n > 0 {
		fprintf(w, "after %d: %d migration(s) stay pending\n", p.To, n)
	}
	if p.PartlyVerified {
		fprintf(w, "warning: %s\n", partlyVerifiedText(p))
	}
}

// partlyVerifiedText says what the verification after install --to did not check.
func partlyVerifiedText(p *engine.Plan) string {
	return fmt.Sprintf("verified in part: missing objects are not checked, %d migration(s) after %d may "+
		"create them", p.AfterTarget(), p.To)
}

// printModules prints the module steps, the tail and the deferred migrations in order.
func printModules(w io.Writer, p *engine.Plan, sql shownSQL) {
	for _, m := range p.Modules {
		if m.Action == engine.ActionMigrate && len(m.Migrations) == 0 {
			fprintf(w, "%s: up to date\n", m.Name)

			continue
		}
		fprintf(w, "%s: %s\n", m.Name, m.Action)
		if len(m.Schema) > 0 {
			fprintf(w, "  schema: %s\n", countFiles(m.Schema))
			printFiles(w, m.Schema, sql, false)
		}
		printObjects(w, m.Objects)
		for _, mig := range m.Migrations {
			if m.MigrationsAfterTail() && mig.Step == engine.StepExecute {
				continue
			}
			printMigration(w, mig, sql)
		}
	}
	if t := p.Tail; t != nil {
		fprintf(w, "tail: %s\n", countFiles(t.Objects))
		printFiles(w, t.Objects, sql, true)
	}
	printDeferredMigrations(w, p, sql)
}

func printDeferredMigrations(w io.Writer, p *engine.Plan, sql shownSQL) {
	for _, m := range p.Modules {
		if !m.MigrationsAfterTail() {
			continue
		}
		var started bool
		for _, mig := range m.Migrations {
			if mig.Step != engine.StepExecute {
				continue
			}
			if !started {
				fprintf(w, "%s: deferred migrations\n", m.Name)
				started = true
			}
			printMigration(w, mig, sql)
		}
	}
}

func printMigration(w io.Writer, mig *engine.MigrationPlan, sql shownSQL) {
	fprintf(w, "  migration %s (%s%s)\n", mig.Path, mig.Step, aliasNote(mig.Aliases))
	for _, d := range mig.Destructive {
		fprintf(w, "    destructive, line %d: %s\n", d.Line, d.What)
	}
	if sql != nil && mig.SQL != "" {
		printSQL(w, sql(mig.SQL, mig.Source))
	}
}

// withoutFileText describes an applied version without its file.
func withoutFileText(wf engine.WithoutFile) string {
	if wf.NewerThanFiles {
		return fmt.Sprintf("applied %d (%s) has no file and is newer than every file: an older release "+
			"over a newer database?", wf.Version, wf.File)
	}

	return fmt.Sprintf("applied %d (%s) has no file: missing from the history of the module", wf.Version, wf.File)
}

// countFiles is "<n> object(s)" with the number skipped by tag.
func countFiles(files []*engine.FilePlan) string {
	skipped := 0
	for _, f := range files {
		if f.Skipped {
			skipped++
		}
	}
	if skipped == 0 {
		return fmt.Sprintf("%d object(s)", len(files))
	}

	return fmt.Sprintf("%d object(s), %d skipped by tag", len(files), skipped)
}

// printFiles lists the objects (always, or with sql) with their SQL (with sql).
func printFiles(w io.Writer, files []*engine.FilePlan, sql shownSQL, always bool) {
	if sql == nil && !always {
		return
	}
	for _, f := range files {
		state := f.Class
		if f.Skipped {
			state = "skipped by tag"
		}
		fprintf(w, "  object %s/%s (%s): %s\n", f.Module, f.Object, state, f.Path)
		if sql != nil && !f.Skipped {
			printSQL(w, sql(f.SQL, f.Source))
		}
	}
}

func printRollback(w io.Writer, steps []*engine.RollbackStep, sql shownSQL) {
	if len(steps) == 0 {
		fprintf(w, "nothing to roll back\n")
	}
	for _, s := range steps {
		fprintf(w, "rollback %s/%s\n", s.Module, s.File)
		if sql != nil {
			printSQL(w, sql(s.SQL, s.Source))
		}
	}
}

func printReapply(w io.Writer, p *engine.ReapplyPlan, sql shownSQL) {
	printRollback(w, []*engine.RollbackStep{p.Down}, sql)
	fprintf(w, "apply %s\n", p.Up.Path)
	if sql != nil {
		printSQL(w, sql(p.Up.SQL, p.Up.Source))
	}
}

func printVerify(w io.Writer, rep *engine.VerifyReport) {
	for _, m := range rep.Modules {
		fprintf(w, "%s: %d present", m.Name, len(m.Present))
		if len(m.Missing) > 0 {
			fprintf(w, ", %d missing", len(m.Missing))
		}
		if len(m.Misplaced) > 0 {
			fprintf(w, ", %d misplaced", len(m.Misplaced))
		}
		fprintf(w, "\n")
		for _, o := range m.Missing {
			fprintf(w, "  missing %s\n", o)
		}
		for _, o := range m.Misplaced {
			fprintf(w, "  misplaced %s: %s\n", o.Object, o)
		}
	}
}

func printStatus(w io.Writer, st *engine.Status) {
	fprintf(w, "mode: %s\n", st.Mode)
	for _, m := range st.Modules {
		state := "not installed"
		if m.Installed {
			state = "installed"
		}
		fprintf(w, "%s: %s, %d applied, %d pending\n", m.Name, state, len(m.Applied), len(m.Pending))
		for _, mig := range m.Applied {
			note := ""
			switch {
			case mig.MissingFile && mig.NewerThanFiles:
				note = " [file missing: newer than every file]"
			case mig.MissingFile:
				note = " [file missing]"
			case mig.Edited:
				note = " [file edited]"
			}
			fprintf(w, "  applied %d %s: %s at %s by %s%s\n", mig.Version, mig.File, mig.Event.Action,
				mig.Event.EventAt.UTC().Format(time.DateTime), mig.Event.AppliedBy, note)
		}
		for _, mig := range m.Pending {
			fprintf(w, "  pending %s", mig.Path)
			if e := mig.Event; e != nil {
				fprintf(w, " (last %s at %s", e.Action, e.EventAt.UTC().Format(time.DateTime))
				if e.RunID != "" && (e.Action == "failed" || e.Action == "unknown") {
					fprintf(w, " by run %s", e.RunID)
				}
				if e.Error != "" {
					fprintf(w, ": %s", firstLine(e.Error))
				}
				fprintf(w, ")")
			}
			fprintf(w, "\n")
		}
	}
}

func printDump(w io.Writer, d *engine.Dump, dir string) {
	verbatim := 0
	for _, f := range d.Files {
		if f.Verbatim {
			verbatim++

			continue
		}
		fprintf(w, "%s (%s)\n", f.Path, f.Kind)
	}
	fprintf(w, "%d object(s) of %s written to %s, %d unchanged kept verbatim\n", len(d.Files), d.Module, dir, verbatim)
	for _, f := range d.InitialData {
		fprintf(w, "initial data of %s: %d row(s) as they are, for everyone who reads the repository\n",
			f.Object, f.Rows)
	}
	if p := d.Portable; p != nil {
		printPortable(w, p)
	}
}

// printPortable prints what a dump wrote as variables and found the environment
// needs (schema dump).
func printPortable(w io.Writer, p *engine.PortableDump) {
	if len(p.Variables) > 0 {
		fprintf(w, "variables (vars of modhouse.yaml):\n")
	}
	for _, v := range p.Variables {
		if v.Required {
			fprintf(w, "  %s: required, the server hides it (%s, %s)\n", v.Name, v.Object, v.Place)

			continue
		}
		fprintf(w, "  %s: %q (%s, %s)\n", v.Name, v.Value, v.Object, v.Place)
	}
	if len(p.Dependencies) > 0 {
		fprintf(w, "the environment must have:\n")
	}
	for _, dep := range p.Dependencies {
		fprintf(w, "  %s %s (%s)\n", strings.ReplaceAll(dep.Kind, "_", " "), dep.Name, dep.Object)
	}
	if len(p.Kept) > 0 {
		fprintf(w, "kept as written, the values of the source (check them for the target):\n")
	}
	for _, k := range p.Kept {
		fprintf(w, "  %s %s: %q\n", k.Object, k.Place, k.Value)
	}
	for _, d := range p.Dropped {
		fprintf(w, "dropped: ${%s} of the previous file of %s lost a place\n", d.Name, d.Object)
	}
	for _, u := range p.Unclassified {
		fprintf(w, "check by hand: %s (engine %s): it may name the environment where the dump does not look\n",
			u.Object, u.Engine)
	}
}

func printDiff(w io.Writer, rep *engine.DiffReport) {
	for _, o := range rep.OnlySource {
		fprintf(w, "only in source: %s\n", o)
	}
	for _, o := range rep.OnlyTarget {
		fprintf(w, "only in target: %s\n", o)
	}
	for _, d := range rep.Different {
		fprintf(w, "different: %s (- source, + target)\n  %s\n", d.Object, strings.ReplaceAll(d.Diff, "\n", "\n  "))
	}
	for _, f := range rep.Fires {
		fprintf(w, "fires differently: %s fires on [%s] in source, on [%s] in target\n", f.View,
			strings.Join(f.Source, ", "), strings.Join(f.Target, ", "))
	}
	for _, o := range rep.Unverified {
		fprintf(w, "matching except values one server hides (not compared): %s\n", o)
	}
	fprintf(w, "%d matching, %d only in source, %d only in target, %d different, %d firing differently\n",
		rep.Matching, len(rep.OnlySource), len(rep.OnlyTarget), len(rep.Different), len(rep.Fires))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")

	return line
}

func printTests(w io.Writer, rep *modtest.Report) {
	total := 0
	for _, m := range rep.Modules {
		failed, skipped := 0, 0
		for _, c := range m.Cases {
			switch {
			case c.Failure != "":
				failed++
				fprintf(w, "FAIL %s/%s\n    %s\n", m.Name, c.Name, strings.ReplaceAll(c.Failure, "\n", "\n    "))
			case c.Skipped != "":
				skipped++
				fprintf(w, "SKIP %s/%s\n    %s\n", m.Name, c.Name, strings.ReplaceAll(c.Skipped, "\n", "\n    "))
			case c.Warning != "":
				fprintf(w, "WARN %s/%s\n    %s\n", m.Name, c.Name, strings.ReplaceAll(c.Warning, "\n", "\n    "))
			}
		}
		total += len(m.Cases)
		fprintf(w, "%s: %d passed, %d failed%s\n", m.Name, len(m.Cases)-failed-skipped, failed, skippedSuffix(skipped))
	}
	for _, p := range rep.Updated {
		fprintf(w, "wrote %s\n", p)
	}
	fprintf(w, "%d case(s), %d failed%s\n", total, rep.Failures(), skippedSuffix(rep.Skips()))
}

// skippedSuffix is ", N skipped" for N > 0.
func skippedSuffix(n int) string {
	if n == 0 {
		return ""
	}

	return fmt.Sprintf(", %d skipped", n)
}

func printConsistency(w io.Writer, rep *check.ConsistencyReport) {
	if rep.Unchanged {
		fprintf(w, "no changes under modules_dir since the base ref: nothing to check\n")

		return
	}
	failed, testsFailed := 0, 0
	for _, m := range rep.Modules {
		problems := m.Problems()
		if len(problems) == 0 {
			fprintf(w, "%s: consistent (%d object(s))%s\n", m.Name, m.Diff.Matching, testsSuffix(len(m.Tests)))
			for _, p := range m.Warnings() {
				fprintf(w, "  %s\n", strings.ReplaceAll(p, "\n", "\n  "))
			}

			continue
		}
		if m.Consistent() {
			testsFailed++
		} else {
			failed++
		}
		fprintf(w, "%s: %d problem(s)\n", m.Name, len(problems))
		for _, p := range append(problems, m.Warnings()...) {
			fprintf(w, "  %s\n", strings.ReplaceAll(p, "\n", "\n  "))
		}
	}
	for _, p := range rep.Updated {
		fprintf(w, "wrote %s\n", p)
	}
	suffix := ""
	if testsFailed > 0 {
		suffix = fmt.Sprintf(", %d with failed tests of migrations", testsFailed)
	}
	fprintf(w, "%d module(s), %d inconsistent%s\n", len(rep.Modules), failed, suffix)
}

// testsSuffix is ", N case(s) of tests of migrations passed" for N > 0.
func testsSuffix(n int) string {
	if n == 0 {
		return ""
	}

	return fmt.Sprintf(", %d case(s) of tests of migrations passed", n)
}

// printProject prints the steps of modhouse check, each with the output of its command.
func printProject(w io.Writer, rep *check.ProjectReport) {
	for _, s := range rep.Checks {
		fprintf(w, "== %s: %s\n", s.Name, strings.ReplaceAll(string(s.Status), "_", " "))
		switch {
		case s.Lint != nil:
			printLint(w, s.Lint)
		case s.Install != nil:
			printPlan(w, s.Install.Plan, nil)
			for _, setting := range s.Install.Settings {
				fprintf(w, "setting of the profile, not of tier Production (production needs it too): %s\n", setting)
			}
		case s.Tests != nil:
			printTests(w, s.Tests)
		case s.Consistency != nil:
			printConsistency(w, s.Consistency)
		}
		if s.Error != nil {
			fprintf(w, "error: %s\n", s.Error.Message)
			if s.Error.Hint != "" {
				fprintf(w, "hint: %s\n", s.Error.Hint)
			}
		}
	}
	failed := []string{}
	for _, s := range rep.Checks {
		if s.Status == check.StatusFailed || s.Status == check.StatusError {
			failed = append(failed, s.Name)
		}
	}
	if len(failed) == 0 {
		fprintf(w, "all checks passed\n")
	} else {
		fprintf(w, "did not pass: %s\n", strings.Join(failed, ", "))
	}
}
