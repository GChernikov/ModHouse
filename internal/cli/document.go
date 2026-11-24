package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/server"
)

// formatVersion is the version of the JSON document; a change that is not an addition
// increments it.
const formatVersion = 1

// document is the outcome of a command in JSON (docs/spec/CLI.md, "Output"): one per
// run, for every outcome.
type document struct {
	FormatVersion int       `json:"format_version"`
	Command       string    `json:"command"`
	OK            bool      `json:"ok"`
	RunID         string    `json:"run_id"`
	Result        any       `json:"result"`
	Error         *docError `json:"error"`
	Messages      []any     `json:"messages"`
	Steps         []any     `json:"steps"`
}

// docError is the error that stopped the command.
type docError struct {
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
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
		var verr *engine.ValidationError
		if errors.As(err, &verr) {
			printViolations(stderr, verr.Violations)
		}
		fprintf(stderr, "error: %s\n", err)
		if hint := server.Explain(err); hint != "" {
			fprintf(stderr, "hint: %s\n", hint)
		}
	}

	return exitCode(err)
}

// document is the JSON document of the outcome of cmd.
func (a *app) document(cmd *cobra.Command, err error) document {
	d := document{
		FormatVersion: formatVersion,
		Command:       strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name())),
		OK:            err == nil,
		RunID:         a.runID,
		Result:        a.result,
		Messages:      []any{},
		Steps:         []any{},
	}
	if err != nil {
		d.Error = &docError{Message: err.Error(), Hint: server.Explain(err)}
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
