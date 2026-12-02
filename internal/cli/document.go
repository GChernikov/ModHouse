package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/server"
)

// formatVersion is the version of the JSON document; a change that is not an addition
// increments it.
const formatVersion = 1

// document is the outcome of a command in JSON (docs/spec/OUTPUT.md, "Output"): one per
// run, for every outcome.
type document struct {
	FormatVersion int               `json:"format_version"`
	Command       string            `json:"command"`
	OK            bool              `json:"ok"`
	RunID         string            `json:"run_id"`
	Result        any               `json:"result"`
	Error         *server.ErrorInfo `json:"error"`
	Messages      []message         `json:"messages"`
	Steps         []engine.RunStep  `json:"steps"`
}

// output keeps the result of the command and its text form; finish prints one of them.
func (a *app) output(v any, text func(w io.Writer)) {
	a.result, a.text = v, text
}

// finish writes the reports, prints the outcome of cmd (the document with --format json,
// else the text of the result) and the error on stderr, and returns the exit code. A
// report that cannot be written is an error of the run.
func (a *app) finish(cmd *cobra.Command, err error, reports []string) int {
	if err == nil && plain(cmd) {
		return ExitCodeOK // help and shell completion print text of their own
	}
	for _, r := range reports {
		if path, ok := reportPath(r); ok {
			if werr := writeDocument(path, a.document(cmd, err)); werr != nil {
				err = errors.Join(err, fmt.Errorf("report %s: %w", path, werr))
			}
		}
	}
	stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
	switch {
	case a.format == formatJSON:
		if jerr := encode(stdout, a.document(cmd, err)); jerr != nil {
			err = errors.Join(err, jerr)
		}
	case a.text != nil:
		a.text(stdout)
	}
	if err != nil {
		a.printError(stderr, err)
	}

	return exitCode(err)
}

// printError prints the error that stopped the run on stderr: as text lines (error:,
// hint:), or with --log-format json as records of the log, its project errors first.
func (a *app) printError(w io.Writer, err error) {
	var verr *engine.ValidationError
	errors.As(err, &verr)
	if a.logFormat != formatJSON {
		if verr != nil {
			printViolations(w, verr.Violations)
		}
		fprintf(w, "error: %s\n", err)
		if sent(err) {
			fprintf(w, "run: %s\n", a.runID)
		}
		if hint := server.Explain(err); hint != "" {
			fprintf(w, "hint: %s\n", hint)
		}

		return
	}
	h, _ := newHandler(w, formatJSON, slog.LevelDebug)
	log := slog.New(h)
	if verr != nil {
		for _, v := range verr.Violations {
			log.Error(v.Message, "code", v.Rule, "module", v.Module, "file", v.Path, "line", v.Line)
		}
	}
	d := server.Describe(err)
	args := []any{"code", d.Code}
	if d.Hint != "" {
		args = append(args, "hint", d.Hint)
	}
	if sent(err) {
		args = append(args, "run", a.runID)
	}
	log.Error(d.Message, args...)
}

// sent reports whether err is the failure of a statement sent to the server: its run
// is then read back from the server by the marker of its statements
// (docs/guides/MIGRATION_PLAYBOOK.md, "If a deployment fails").
func sent(err error) bool { return errcode.PlaceOf(err).Statement > 0 }

// document is the JSON document of the outcome of cmd.
func (a *app) document(cmd *cobra.Command, err error) document {
	d := document{
		FormatVersion: formatVersion,
		Command:       strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name())),
		OK:            err == nil,
		RunID:         a.runID,
		Result:        a.result,
		Messages:      append(a.messages.all(), reportMessages(a.result)...),
		Steps:         append([]engine.RunStep{}, a.steps...),
	}
	if err != nil {
		d.Error = server.Describe(err)
		d.Messages = append(d.Messages, errMessages(err)...)
	}

	return d
}

// plain reports whether cmd prints text of its own: help, shell completion, a command
// group without a command.
func plain(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			return true
		}
	}
	help, _ := cmd.Flags().GetBool("help")

	return help || !cmd.Runnable()
}

func encode(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	return enc.Encode(v)
}

func writeDocument(path string, d document) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}

	return errors.Join(encode(f, d), f.Close())
}
