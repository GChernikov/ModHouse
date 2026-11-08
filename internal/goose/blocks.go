package goose

import (
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// blocks returns prepared SQL with every statement of the lexer (sqlfile.Statements) in
// its own StatementBegin / StatementEnd block, so that goose sends the statements
// validation sees. goose alone ends a statement at a line whose last word ends with
// `;`: a `;` at the end of a line inside a `//`, `#` or `/* */` comment or a multi-line
// literal would cut the statement there, and two statements on a line would go as one.
// Comments between statements are dropped; those inside a statement are kept.
func blocks(sql string) string {
	var b strings.Builder
	section := sqlfile.Section(0)
	for _, s := range sqlfile.Statements(sql) {
		if s.Section != section {
			section = s.Section
			if section == sqlfile.Down {
				b.WriteString("-- +goose Down\n")
			} else {
				b.WriteString("-- +goose Up\n")
			}
		}
		first, last := s.Tokens[0], s.Tokens[len(s.Tokens)-1]
		b.WriteString("-- +goose StatementBegin\n")
		b.WriteString(sql[first.Off:last.End])
		b.WriteString(";\n-- +goose StatementEnd\n")
	}
	if section == 0 {
		b.WriteString("-- +goose Up\n")
	}

	return b.String()
}
