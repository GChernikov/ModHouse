//go:build e2e

package e2e_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/rogpeppe/go-internal/txtar"
	"gopkg.in/yaml.v3"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// rulesSpec holds the examples of the rules (docs/ROADMAP.md, S, "Examples of rules are
// tested").
const rulesSpec = "../docs/spec/RULES.md"

// TestRuleExamples runs the examples of docs/spec/RULES.md: each txtar block under the
// heading of a rule is a small project (base/ the state of the base branch) whose comment
// is a terminal session, "$ modhouse ARGS" followed by its expected stdout and "[exit N]"
// when the code is not 0. It runs as a script of TestScripts: a git repository whose
// branch main holds base/ (the project itself without base/), the files of the project
// on top, a database of its own when a command needs one (MODHOUSE_DSN), the stdout and
// the exit code of each command compared. An example runs on the topology of its
// modhouse.yaml (topology.mode, single by default) only, and on a server of the default
// configuration: on another one modhouse check lists the settings of its profile.
func TestRuleExamples(t *testing.T) {
	spec, err := os.ReadFile(rulesSpec)
	if err != nil {
		t.Fatal(err)
	}
	examples, err := ruleExamples(string(spec))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, block := range examples {
		script, err := exampleScript(block)
		if err != nil {
			t.Fatalf("%s, example of %s: %v", rulesSpec, name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".txtar"), script, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := scriptParams(t, chtest.LoadEnv(t))
	p.Dir = dir
	testscript.Run(t, p)
}

// ruleHeading is the heading of a rule or a project error in RULES.md.
var ruleHeading = regexp.MustCompile("^#{2,4} `([a-z_]+)`$")

// ruleExamples returns the txtar blocks of spec by the rule whose section holds them.
func ruleExamples(spec string) (map[string]string, error) {
	out := map[string]string{}
	rule, block, in := "", []string(nil), false
	for i, line := range strings.Split(spec, "\n") {
		switch {
		case in && line == "```":
			if _, dup := out[rule]; dup {
				return nil, fmt.Errorf("line %d: a second example of %s", i+1, rule)
			}
			out[rule], in = strings.Join(block, "\n")+"\n", false
		case in:
			block = append(block, line)
		case line == "```txtar":
			if rule == "" {
				return nil, fmt.Errorf("line %d: an example outside the section of a rule", i+1)
			}
			block, in = nil, true
		default:
			if m := ruleHeading.FindStringSubmatch(line); m != nil {
				rule = m[1]
			}
		}
	}
	if in {
		return nil, fmt.Errorf("the example of %s is not closed", rule)
	}

	return out, nil
}

// exampleCommand is a command of the session of an example.
type exampleCommand struct {
	args   string
	stdout string
	code   string
}

// exitLine marks the exit code of a command that is not 0.
var exitLine = regexp.MustCompile(`^\[exit (\d+)\]$`)

// exampleScript turns an example into a script of TestScripts.
func exampleScript(block string) ([]byte, error) {
	a := txtar.Parse([]byte(block))
	commands, err := exampleSession(string(a.Comment))
	if err != nil {
		return nil, err
	}
	base, topology := false, "single"
	for _, f := range a.Files {
		base = base || strings.HasPrefix(f.Name, "base/")
		if f.Name == "modhouse.yaml" {
			var c struct {
				Topology struct {
					Mode string `yaml:"mode"`
				} `yaml:"topology"`
			}
			if err := yaml.Unmarshal(f.Data, &c); err != nil {
				return nil, fmt.Errorf("modhouse.yaml: %w", err)
			}
			if c.Topology.Mode != "" {
				topology = c.Topology.Mode
			}
		}
	}
	var s strings.Builder
	fmt.Fprintf(&s, "[!topology:%s] skip 'the example is written for topology %s'\n", topology, topology)
	s.WriteString("[!default_config] skip 'what a server configured unlike the defaults prints differs'\n")
	s.WriteString("exec git init -q -b main\n")
	if base {
		s.WriteString("exec git --work-tree=base add -A\nexec git commit -q -m base\nrm base\n")
	} else {
		s.WriteString("exec git add -A\nexec git commit -q -m base\n")
	}
	for _, c := range commands {
		if verb, _, _ := strings.Cut(c.args, " "); verb != "lint" {
			s.WriteString("db example\nenv MODHOUSE_DSN=$E2E_DSN\n")

			break
		}
	}
	for i, c := range commands {
		out := fmt.Sprintf(".example/%d.out", i+1)
		if c.code != "0" {
			s.WriteString("! ")
		}
		fmt.Fprintf(&s, "modhouse %s\ncode %s\ncmp stdout %s\n", c.args, c.code, out)
		a.Files = append(a.Files, txtar.File{Name: out, Data: []byte(c.stdout)})
	}
	a.Comment = []byte(s.String())

	return txtar.Format(a), nil
}

// exampleSession reads the commands of the terminal session of an example.
func exampleSession(session string) ([]exampleCommand, error) {
	var commands []exampleCommand
	for line := range strings.SplitSeq(strings.TrimRight(session, "\n"), "\n") {
		args, isCommand := strings.CutPrefix(line, "$ ")
		switch {
		case isCommand:
			rest, ok := strings.CutPrefix(args, "modhouse ")
			if !ok {
				return nil, fmt.Errorf("%q: an example runs modhouse only", line)
			}
			commands = append(commands, exampleCommand{args: rest, code: "0"})
		case len(commands) == 0 && strings.TrimSpace(line) == "":
		case len(commands) == 0:
			return nil, fmt.Errorf("%q before the first command", line)
		default:
			c := &commands[len(commands)-1]
			if m := exitLine.FindStringSubmatch(line); m != nil {
				c.code = m[1]

				continue
			}
			c.stdout += line + "\n"
		}
	}
	if len(commands) == 0 {
		return nil, errors.New("no command")
	}
	for i := range commands {
		commands[i].stdout = strings.TrimRight(commands[i].stdout, "\n")
		if commands[i].stdout != "" {
			commands[i].stdout += "\n"
		}
	}

	return commands, nil
}
