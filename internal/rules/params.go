package rules

import (
	"fmt"
	"slices"
)

// ParamKind is the type of a parameter of a rule (modhouse.yaml rules.<name>.<param>).
type ParamKind int

// The kinds of parameters.
const (
	ParamList   ParamKind = iota + 1 // a list of strings
	ParamString                      // a string
	ParamBool                        // true or false
)

func (k ParamKind) String() string {
	switch k {
	case ParamList:
		return "a list of strings"
	case ParamString:
		return "a string"
	case ParamBool:
		return "true or false"
	default:
		return "nothing"
	}
}

// Accepts reports whether a value of the config (YAML decoded) is of the kind.
func (k ParamKind) Accepts(v any) bool {
	switch k {
	case ParamList:
		l, ok := v.([]any)
		for _, e := range l {
			_, s := e.(string)
			ok = ok && s
		}

		return ok
	case ParamString:
		switch v.(type) {
		case string, int, float64:
			return true
		}
	case ParamBool:
		_, ok := v.(bool)

		return ok
	}

	return false
}

// Parametrised is a rule with parameters: their names and kinds.
type Parametrised interface {
	Params() map[string]ParamKind
}

// Choices is a rule whose string parameters take one of a few values, by parameter.
type Choices interface {
	Choices() map[string][]string
}

// list returns the list parameter of a rule, def when it is not set.
func (c *Context) list(rule, key string, def []string) []string {
	v, ok := c.Params[rule][key].([]any)
	if !ok {
		return def
	}
	out := make([]string, 0, len(v))
	for _, e := range v {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}

	return out
}

// str returns the string parameter of a rule, def when it is not set.
func (c *Context) str(rule, key, def string) string {
	switch v := c.Params[rule][key].(type) {
	case string:
		return v
	case int, float64:
		return fmt.Sprint(v)
	default:
		return def
	}
}

// flag returns the boolean parameter of a rule, def when it is not set.
func (c *Context) flag(rule, key string, def bool) bool {
	if v, ok := c.Params[rule][key].(bool); ok {
		return v
	}

	return def
}

// Note records something a rule could not check and why (ValidationReport notes); a
// note said twice is kept once.
func (c *Context) Note(rule, text string) {
	n := text + " [" + rule + "]"
	if !slices.Contains(c.notes, n) {
		c.notes = append(c.notes, n)
	}
}

// Notes returns the notes of the rules run with the Context, sorted.
func (c *Context) Notes() []string { return slices.Sorted(slices.Values(c.notes)) }
