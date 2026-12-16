package sqlfile

import (
	"bufio"
	"strings"
)

// aliasMark starts the line with which earlier releases named a migration in a migrator
// used before modhouse: -- +modhouse alias <name>.
const aliasMark = "-- +modhouse alias"

// Aliases returns the text after every alias line of a migration, trimmed, in file
// order. The line has no effect any more (rule migration_aliases warns about it).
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
