package sqlfile

// QueryParam is a parameter of a query, {name:Type}: its value is passed with the query
// (the parameters of the HTTP interface and of the native protocol).
type QueryParam struct {
	Name string
	Type string // as written
}

// QueryParams returns the parameters of the query src in the order of their first use,
// each once; none inside strings, quoted identifiers or comments.
func QueryParams(src string) []QueryParam {
	toks := LexCode(src)
	var out []QueryParam
	seen := make(map[string]bool)
	for i := 0; i+3 < len(toks); i++ {
		if !toks[i].Is("{") || toks[i+1].Kind != Word || !toks[i+2].Is(":") {
			continue
		}
		end := i + 3
		for end < len(toks) && !toks[end].Is("}") && !toks[end].Is("{") {
			end++
		}
		if end == len(toks) || !toks[end].Is("}") || end == i+3 {
			continue
		}
		name := toks[i+1].Text
		if !seen[name] {
			seen[name] = true
			out = append(out, QueryParam{Name: name, Type: src[toks[i+3].Off:toks[end-1].End]})
		}
		i = end
	}

	return out
}
