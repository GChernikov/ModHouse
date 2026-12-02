package cli

import (
	"errors"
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

// ParseCommand finds the command of args (without "modhouse") and checks its flags and
// arguments as a run would, without running it; it returns the path of the command.
func ParseCommand(args []string) (string, error) {
	root, _ := newRoot()
	cmd, rest, err := root.Find(args)
	if err != nil {
		return "", err
	}
	if cmd == root || plain(cmd) || !cmd.Runnable() {
		return "", errors.New("no command that runs")
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return "", err
	}
	if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
		return "", err
	}
	if err := cmd.ValidateRequiredFlags(); err != nil {
		return "", err
	}

	return strings.TrimPrefix(cmd.CommandPath(), root.Name()+" "), nil
}

// Shorts returns the one-line description of every command of Commands, by its path.
func Shorts() map[string]string {
	root, _ := newRoot()
	out := map[string]string{}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c != root && !plain(c) {
			out[strings.TrimPrefix(c.CommandPath(), root.Name()+" ")] = c.Short
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)

	return out
}
