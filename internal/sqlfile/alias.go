package sqlfile

import (
	"bufio"
	"strings"
)

// aliasMark starts the line of a migration that names it in a migrator used before
// modhouse: -- +modhouse alias <name> (docs/spec/MODULE_FORMAT.md, "Aliases").
const aliasMark = "-- +modhouse alias"

// Aliases returns the text after every alias line of a migration, trimmed, in file
// order. The text is opaque: modhouse only compares it with the names the previous
// migrator applied (adopt.previous).
func Aliases(raw string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(nil, len(raw)+1)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), aliasMark)
		if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		out = append(out, strings.TrimSpace(rest))
	}

	return out
}

// AliasValue returns the aliases of a migration as recorded in the journal: separated
// by spaces ("" if none).
func AliasValue(raw string) string {
	return strings.Join(Aliases(raw), " ")
}
