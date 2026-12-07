package sqlfile

// Original lexical lifecycle implementation, retained only as a test oracle.
type lexicalTrace struct { *Trace; detached map[string]*Origin }

// History follows the objects through the statements of scripts in the order they ran
// (Trace). It is lexical: a CREATE … IF NOT EXISTS of an existing object is skipped,
// DROP (of one name or several) and DETACH remove, RENAME and EXCHANGE move, ALTER TABLE
// records a change; REPLACE TABLE and ATTACH make an object whose definition the
// statement does not tell (Origin.Full false: it comes from the server, never from a
// definition before it); statements it does not know leave the objects alone. A
// database qualifier is ignored (one database per project).
func History(scripts []Script) *Trace {
	h := &lexicalTrace{Trace: &Trace{Origins: map[string]*Origin{}, Gone: map[string]Located{}}, detached: map[string]*Origin{}}
	for i, sc := range scripts {
		for _, st := range Statements(sc.Raw) {
			if st.Section == Up {
				h.statement(Located{Script: i, Statement: st}, sc.Raw)
			}
		}
	}

	return h.Trace
}

// set makes name the object of origin o (nil: no object, l removed it).
func (h *lexicalTrace) set(name string, o *Origin, l Located) {
	if o == nil {
		delete(h.Origins, name)
		h.Gone[name] = l

		return
	}
	h.Origins[name] = o
	delete(h.Gone, name)
}

func (h *lexicalTrace) statement(l Located, raw string) {
	st := l.Statement
	switch st.Keyword(0) {
	case kwCreate:
		if c, ok := ParseCreate(st); ok && (!c.IfNotExists || c.OrReplace || h.Origins[c.Name] == nil) {
			h.set(c.Name, h.created(l, c, raw), l)
		}
	case kwReplace, kwAttach:
		h.attached(l)
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			for _, n := range d.Names {
				h.set(n.Name, nil, l)
			}
		}
	case kwDetach:
		h.detach(l)
	case kwRename:
		h.rename(l)
	case kwExchange:
		if a, b, ok := exchange(st); ok {
			oa, ob := h.Origins[a], h.Origins[b]
			h.moved(a, ob, l)
			h.moved(b, oa, l)
		}
	case kwAlter:
		if name, defines, ok := alterOf(st); ok && h.Origins[name] != nil {
			o := h.Origins[name]
			o.Changes = append(o.Changes, l)
			if defines {
				o.LastAlter = &l
			}
			o.alter(l, raw)
		}
	}
}

// attached records a REPLACE TABLE or an ATTACH: an object whose definition the statement
// does not tell, or for an ATTACH of a name alone, the object DETACH removed.
func (h *lexicalTrace) attached(l Located) {
	for _, n := range Changes(l.Statement) {
		if o := h.detached[n.Name]; o != nil && l.Keyword(0) == kwAttach && !defines(l.Statement) {
			h.set(n.Name, o, l)

			continue
		}
		o := &Origin{Definition: l}
		if _, _, last, ok := objectNameAt(l.Statement, 2); ok && l.Keyword(0) == kwReplace {
			h.copies(o, asSource(l.Statement, l.Tokens[last].End)) // REPLACE TABLE name …
		}
		h.set(n.Name, o, l)
	}
}

// detach records a DETACH: the object is gone, and kept for an ATTACH of its name.
func (h *lexicalTrace) detach(l Located) {
	for _, n := range Changes(l.Statement) {
		h.detached[n.Name] = h.Origins[n.Name]
		h.set(n.Name, nil, l)
	}
}

// rename moves the objects of RENAME TABLE | DICTIONARY a TO b[, …].
func (h *lexicalTrace) rename(l Located) {
	for _, p := range renames(l.Statement) {
		if o := h.Origins[p[0]]; o != nil {
			h.set(p[0], nil, l)
			h.moved(p[1], o, l)
		}
	}
}

// moved records that l gave the object o the name (nil: the name is free).
func (h *lexicalTrace) moved(name string, o *Origin, l Located) {
	h.set(name, o, l)
	if o != nil {
		o.Renamed = true
		o.Changes = append(o.Changes, l)
	}
}

// exchange returns the first pair of an EXCHANGE TABLES or DICTIONARIES.
func exchange(st Statement)(string,string,bool){
 if k:=st.Keyword(1);k!=kwTables&&k!="DICTIONARIES"{return "","",false}
 names:=namePairs(st)
 if len(names)<2{return "","",false}
 return names[0].Name,names[1].Name,true
}

