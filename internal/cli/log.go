package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// logLevels are the values of --log-level: the four levels, and warn for warning.
var logLevels = map[string]slog.Level{
	levelDebug:   slog.LevelDebug,
	levelInfo:    slog.LevelInfo,
	levelWarning: slog.LevelWarn,
	"warn":       slog.LevelWarn,
	levelError:   slog.LevelError,
}

// The names of the levels in the log, the document and --log-level.
const (
	levelError   = "error"
	levelWarning = "warning"
	levelInfo    = "info"
	levelDebug   = "debug"
)

// levelName is the name of a level in the log and the document: error, warning, info,
// debug.
func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return levelError
	case l >= slog.LevelWarn:
		return levelWarning
	case l >= slog.LevelInfo:
		return levelInfo
	default:
		return levelDebug
	}
}

// newHandler is the handler of the log on w in format (text or json), with the names of
// levelName.
func newHandler(w io.Writer, format string, level slog.Leveler) (slog.Handler, error) {
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if l, ok := a.Value.Any().(slog.Level); ok && a.Key == slog.LevelKey {
			a.Value = slog.StringValue(levelName(l))
		}

		return a
	}}
	switch format {
	case formatText:
		return slog.NewTextHandler(w, opts), nil
	case formatJSON:
		return slog.NewJSONHandler(w, opts), nil
	}

	return nil, fmt.Errorf("%w: --log-format must be text or json, got %q", errUsage, format)
}

func (a *app) initLogger(w io.Writer) error {
	level, ok := logLevels[strings.ToLower(a.flags.LogLevel)]
	if !ok {
		return fmt.Errorf("%w: --log-level must be debug, info, warning or error, got %q", errUsage,
			a.flags.LogLevel)
	}
	h, err := newHandler(w, a.flags.LogFormat, level)
	if err != nil {
		return err
	}
	a.logger = slog.New(&collector{inner: h, sink: &a.messages})

	return nil
}

// message is an entry of messages of the document (docs/spec/OUTPUT.md, "Output").
type message struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
	errcode.Place
	Object string         `json:"object,omitempty"`
	Attrs  map[string]any `json:"attrs,omitempty"`
}

// messages are the messages of a run; the same message twice is kept once (the scratch
// engines of check consistency warn of the same server).
type messages struct {
	mu   sync.Mutex
	list []message
}

func (m *messages) add(msg message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(m.list, func(x message) bool { return reflect.DeepEqual(x, msg) }) {
		m.list = append(m.list, msg)
	}
}

// all returns the messages, an empty list when none.
func (m *messages) all() []message {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]message{}, m.list...)
}

// collector passes the records of the log to inner and adds the warnings and errors to
// sink whatever the level of inner: the document does not depend on --log-level.
type collector struct {
	inner slog.Handler
	attrs []slog.Attr
	sink  *messages
}

func (c *collector) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn || c.inner.Enabled(ctx, l)
}

func (c *collector) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		c.sink.add(recordMessage(r, c.attrs))
	}
	if !c.inner.Enabled(ctx, r.Level) {
		return nil
	}

	return c.inner.Handle(ctx, r) //nolint:wrapcheck // the handler of the log
}

func (c *collector) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &collector{inner: c.inner.WithAttrs(attrs), attrs: append(slices.Clip(c.attrs), attrs...), sink: c.sink}
}

func (c *collector) WithGroup(name string) slog.Handler {
	return &collector{inner: c.inner.WithGroup(name), attrs: c.attrs, sink: c.sink}
}

// recordMessage is the message of a record: the attributes code, module, object and file
// are its fields, the others its attrs.
func recordMessage(r slog.Record, attrs []slog.Attr) message {
	m := message{Level: levelName(r.Level), Message: r.Message}
	add := func(a slog.Attr) bool {
		v := a.Value.Resolve()
		switch a.Key {
		case "code":
			m.Code = v.String()
		case "module":
			m.Module = v.String()
		case "object":
			m.Object = v.String()
		case "file":
			m.File = v.String()
		default:
			if m.Attrs == nil {
				m.Attrs = make(map[string]any)
			}
			m.Attrs[a.Key] = attrValue(v)
		}

		return true
	}
	for _, a := range attrs {
		add(a)
	}
	r.Attrs(add)

	return m
}

// attrValue is a value of an attribute as JSON shows it: an error and a duration as
// their text.
func attrValue(v slog.Value) any {
	switch x := v.Any().(type) {
	case error:
		return x.Error()
	case fmt.Stringer:
		return x.String()
	}

	return v.Any()
}
