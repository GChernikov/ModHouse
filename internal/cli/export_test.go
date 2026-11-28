package cli

import (
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// WithOutput sets the writers for regular and error output (defaults: os.Stdout,
// os.Stderr).
func WithOutput(stdout, stderr io.Writer) Option {
	return func(s *settings) {
		s.stdout = stdout
		s.stderr = stderr
	}
}

// Commands returns the paths of the commands of modhouse that run (without "modhouse",
// help and shell completion), e.g. "check consistency".
func Commands() []string {
	root, _ := newRoot()
	root.InitDefaultCompletionCmd()
	var out []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c != root && !plain(c) {
			out = append(out, strings.TrimPrefix(c.CommandPath(), root.Name()+" "))
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)

	return out
}
