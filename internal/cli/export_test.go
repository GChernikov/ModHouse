package cli

import "io"

// WithOutput sets the writers for regular and error output (defaults: os.Stdout,
// os.Stderr).
func WithOutput(stdout, stderr io.Writer) Option {
	return func(s *settings) {
		s.stdout = stdout
		s.stderr = stderr
	}
}
