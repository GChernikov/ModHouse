package sqlfile

import "slices"

// Name is an object a statement names. Database is "" when the name is unqualified, and
// ${NAME} when it is a placeholder.
type Name struct {
	Database string
	Name     string
}

// Changes returns the objects a statement changes: the object of a CREATE and the TO
// target of a materialized view; the table of ALTER TABLE, TRUNCATE, INSERT INTO, DELETE
// FROM and UPDATE; the table of REPLACE TABLE; the object of DROP, ATTACH and DETACH; both names of each pair of
// RENAME and EXCHANGE. Other statements change nothing it can name.
func Changes(st Statement) []Name {
	switch st.Keyword(0) {
	case kwCreate:
		return createChanges(st)
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			return d.Names
		}

		return nameAfter(st, 1, "TEMPORARY", kwTable, kwView, kwDict, kwIf, kwExists, "MATERIALIZED")
	case kwAttach, kwDetach:
		return nameAfter(st, 1, "TEMPORARY", kwTable, kwView, kwDict, kwIf, kwNot, kwExists, "MATERIALIZED")
	case kwAlter:
		if st.Keyword(1) != kwTable {
			return nil
		}

		return nameAfter(st, 2, kwIf, kwExists)
	case "TRUNCATE":
		return nameAfter(st, 1, "TEMPORARY", kwTable, kwIf, kwExists)
	case kwInsert:
		if st.Keyword(1) != "INTO" || st.Keyword(2) == "FUNCTION" {
			return nil
		}

		return nameAfter(st, 2, kwTable)
	case "DELETE":
		if st.Keyword(1) != "FROM" {
			return nil
		}

		return nameAfter(st, 2)
	case "UPDATE":
		return nameAfter(st, 1)
	case kwReplace:
		return nameAfter(st, 1, kwTable)
	case kwRename, kwExchange:
		return namePairs(st)
	}

	return nil
}

// createChanges returns the object of a CREATE and the TO target of a materialized view.
func createChanges(st Statement) []Name {
	cr, ok := ParseCreate(st)
	if !ok {
		return nil
	}
	out := []Name{{cr.Database, cr.Name}}
	if cr.Kind != MaterializedView {
		return out
	}
	for i, t := range topLevel(st.Tokens) {
		if t.Is("AS") {
			break
		}
		if t.Is("TO") {
			if db, name, _, ok := objectNameAt(st, i+1); ok {
				out = append(out, Name{db, name})
			}

			break
		}
	}

	return out
}

// nameAfter returns the object name at token i, after any of the words skip.
func nameAfter(st Statement, i int, skip ...string) []Name {
	for i < len(st.Tokens) && slices.Contains(skip, st.Keyword(i)) {
		i++
	}
	db, name, ok := objectName(st, i)
	if !ok {
		return nil
	}

	return []Name{{db, name}}
}

// namePairs returns the names of RENAME TABLE | DICTIONARY a TO b[, …] and EXCHANGE
// TABLES | DICTIONARIES a AND b.
func namePairs(st Statement) []Name {
	sep := "TO"
	if st.Keyword(0) == kwExchange {
		sep = "AND"
	}
	var out []Name
	for i := 2; i < len(st.Tokens); {
		db, from, last, ok := objectNameAt(st, i)
		if !ok || st.Keyword(last+1) != sep {
			return out
		}
		db2, to, end, ok := objectNameAt(st, last+2)
		if !ok {
			return out
		}
		out = append(out, Name{db, from}, Name{db2, to})
		if end+1 >= len(st.Tokens) || !st.Tokens[end+1].Is(",") {
			return out
		}
		i = end + 2
	}

	return out
}
