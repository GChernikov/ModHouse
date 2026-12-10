package sqlfile

import "strings"

// RenamedTables returns the pairs [from, to] of RENAME TABLE a TO b[, c TO d]; nil for
// another statement.
func RenamedTables(st Statement) [][2]string {
	if st.Keyword(0) != kwRename || (st.Keyword(1) != kwTable && st.Keyword(1) != kwTables) {
		return nil
	}

	return renames(st)
}

// renames projects qualified name pairs onto the project database.
func renames(st Statement) [][2]string {
	if k := st.Keyword(1); k != kwTable && k != kwDict && k != kwTables && k != "DICTIONARIES" {
		return nil
	}
	names := namePairs(st)
	var out [][2]string
	for i := 0; i+1 < len(names); i += 2 {
		out = append(out, [2]string{names[i].Name, names[i+1].Name})
	}
	return out
}

// dataCommands are the first words of the ALTER commands that leave the definition
// alone.
var dataCommands = map[string]bool{
	"DELETE": true, "UPDATE": true, "DETACH": true, "ATTACH": true, "FREEZE": true, "UNFREEZE": true,
	"MOVE": true, "FETCH": true, "MATERIALIZE": true, "CLEAR": true, "APPLY": true, "REPLACE": true,
}

func definesCommand(st Statement, i int) bool {
	w := st.Keyword(i)
	switch {
	case w == "":
		return false
	case dataCommands[w]:
		return false
	case w == kwDrop:
		next := st.Keyword(i + 1)

		return next != "PARTITION" && next != "PART" && next != "DETACHED"
	default:
		return true
	}
}

// NameEdit returns the CREATE statement text src with the object named name, without a
// database qualifier (a schema file names its object unqualified, rule
// file_object_name), and IF NOT EXISTS added where the rule idempotent_ddl needs it (any
// kind but a view, without OR REPLACE).
func NameEdit(src, name string) string {
	sts := Statements(src)
	if len(sts) == 0 {
		return src
	}
	c, ok := ParseCreate(sts[0])
	if !ok {
		return src
	}
	var last Token // the last token of [db.]name
	for _, t := range sts[0].Tokens {
		if t.End == c.End {
			last = t
		}
	}
	written := name
	switch {
	case c.Name == name && last.Kind == Ident:
		written = last.Text
	case last.Kind == Ident || !bare(name):
		written = QuoteName(name)
	}
	prefix := ""
	if c.Kind != View && !c.IfNotExists && !c.OrReplace {
		prefix = "IF NOT EXISTS "
	}

	return src[:c.Off] + prefix + written + src[c.End:]
}

// bare reports whether name can be written without quotes.
func bare(name string) bool {
	if name == "" || !isWordStart(name[0]) {
		return false
	}

	return !strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}
