package cli

import (
	"errors"
	"fmt"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/modtest"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/server"
)

// reportMessages projects the findings of the result of a command into messages
// (docs/spec/OUTPUT.md, "Output"): the only code that knows the reports, so the renderers
// of the document know messages only. A fact of a result is never logged as well.
func reportMessages(result any) []message {
	switch r := result.(type) {
	case *engine.ValidationReport:
		out := violationMessages(r.Violations)
		for _, n := range r.Notes {
			out = append(out, message{Level: levelInfo, Code: "note", Message: n})
		}

		return out
	case *modtest.Report:
		return testMessages(r)
	case *check.ConsistencyReport:
		return consistencyMessages(r)
	case *engine.VerifyReport:
		var out []message
		for _, m := range r.Modules {
			for _, o := range m.Missing {
				out = append(out, objectMessage("verify_failed", m.Name, o, "missing"))
			}
			for _, o := range m.Misplaced {
				out = append(out, objectMessage("verify_failed", m.Name, o.Object, "misplaced: "+o.String()))
			}
		}

		return out
	case *engine.DiffReport:
		return diffMessages(r)
	case *engine.Plan:
		out := withoutFileMessages(r)
		if r.PartlyVerified {
			out = append(out, message{Level: levelWarning, Code: "partly_verified", Message: partlyVerifiedText(r)})
		}

		return out
	case *engine.Status:
		return withoutFileMessages(r)
	case *check.ProjectReport:
		return checkMessages(r)
	}

	return nil
}

// withoutFileMessages are the warnings of the applied versions without a file of a plan
// or a status.
func withoutFileMessages(result any) []message {
	var out []message
	switch r := result.(type) {
	case *engine.Plan:
		for _, m := range r.Modules {
			for _, wf := range m.AppliedWithoutFile {
				out = append(out, withoutFileMessage(m.Name, wf))
			}
		}
	case *engine.Status:
		for _, m := range r.Modules {
			for _, a := range m.Applied {
				if a.MissingFile {
					out = append(out, withoutFileMessage(m.Name, engine.WithoutFile{
						Version: a.Version, File: a.File, NewerThanFiles: a.NewerThanFiles,
					}))
				}
			}
		}
	}

	return out
}

// checkMessages are the messages of the reports of the steps of modhouse check; the
// error of the step that did not pass is the error of the run.
func checkMessages(r *check.ProjectReport) []message {
	var out []message
	for _, s := range r.Checks {
		switch {
		case s.Lint != nil:
			out = append(out, reportMessages(s.Lint)...)
		case s.Install != nil:
			out = append(out, reportMessages(s.Install.Plan)...)
		case s.Tests != nil:
			out = append(out, reportMessages(s.Tests)...)
		case s.Consistency != nil:
			out = append(out, reportMessages(s.Consistency)...)
		}
	}

	return out
}

// errMessages are the messages of the error that stopped the run: the project errors it
// carries, then the error itself, the last message.
func errMessages(err error) []message {
	var out []message
	var verr *engine.ValidationError
	if errors.As(err, &verr) {
		out = violationMessages(verr.Violations)
	}

	return append(out, errorMessage(server.Describe(err)))
}

func errorMessage(d *server.ErrorInfo) message {
	return message{Level: levelError, Code: d.Code, Message: d.Message, Place: d.Place}
}

func violationMessages(vs []engine.Violation) []message {
	out := make([]message, 0, len(vs))
	for _, v := range vs {
		out = append(out, message{
			Level: string(v.Level), Code: v.Rule, Message: v.Message,
			Place: errcode.Place{Module: v.Module, File: v.Path, Line: v.Line},
		})
	}

	return out
}

func objectMessage(code, module, object, text string) message {
	return message{
		Level: levelError, Code: code, Message: fmt.Sprintf("%s: %s", object, text),
		Place: errcode.Place{Module: module}, Object: object,
	}
}

func testMessages(r *modtest.Report) []message {
	var out []message
	for _, m := range r.Modules {
		for _, c := range m.Cases {
			switch {
			case c.Failure != "":
				out = append(out, objectMessage("tests_failed", m.Name, c.Name, c.Failure))
			case c.Warning != "":
				msg := objectMessage(project.RuleModuleDependencies, m.Name, c.Name, c.Warning)
				msg.Level = levelWarning
				out = append(out, msg)
			}
		}
	}

	return out
}

func consistencyMessages(r *check.ConsistencyReport) []message {
	var out []message
	for _, m := range r.Modules {
		for _, p := range m.Differences() {
			out = append(out, moduleMessage(levelError, "inconsistent", m.Name, p))
		}
		for _, p := range m.Contract {
			out = append(out, moduleMessage(levelError, "public_contract", m.Name, p))
		}
		for _, p := range m.Roundtrip {
			out = append(out, moduleMessage(levelError, "down_roundtrip", m.Name, p))
		}
		for _, c := range m.Tests {
			if c.Failure != "" {
				out = append(out, objectMessage("tests_failed", m.Name, c.Name, c.Failure))
			}
		}
		for _, w := range m.ContractWarnings {
			out = append(out, moduleMessage(levelWarning, "public_contract", m.Name, w))
		}
		for _, w := range m.RoundtripWarnings {
			out = append(out, moduleMessage(levelWarning, "down_roundtrip", m.Name, w))
		}
	}

	return out
}

// withoutFileMessage is the warning of an applied version without its file: two codes,
// newer than every file or missing from the history.
func withoutFileMessage(module string, wf engine.WithoutFile) message {
	code := "applied_file_missing"
	if wf.NewerThanFiles {
		code = "applied_newer_than_files"
	}

	return message{
		Level: levelWarning, Code: code, Message: withoutFileText(wf),
		Place: errcode.Place{Module: module, Version: wf.Version, File: wf.File},
	}
}

func moduleMessage(level, code, module, text string) message {
	return message{Level: level, Code: code, Message: text, Place: errcode.Place{Module: module}}
}

// hiddenViewArgsText is the warning of diff about an object whose arguments of
// parameterised views neither database shows.
const hiddenViewArgsText = "the server hides the arguments of the parameterised views it calls (26.11+): " +
	"their values are not compared"

func diffMessages(r *engine.DiffReport) []message {
	out := make([]message, 0, len(r.OnlySource)+len(r.OnlyTarget)+len(r.Different)+len(r.Fires))
	for _, o := range r.OnlySource {
		out = append(out, objectMessage("databases_differ", "", o, "only in source"))
	}
	for _, o := range r.OnlyTarget {
		out = append(out, objectMessage("databases_differ", "", o, "only in target"))
	}
	for _, d := range r.Different {
		out = append(out, objectMessage("databases_differ", "", d.Object, "different (- source, + target)\n"+d.Diff))
	}
	for _, f := range r.Fires {
		out = append(out, objectMessage("databases_differ", "", f.View, "fires differently"))
	}
	for _, o := range r.HiddenViewArgs {
		m := objectMessage("diff_hidden_view_args", "", o, hiddenViewArgsText)
		m.Level = levelWarning
		out = append(out, m)
	}

	return out
}
