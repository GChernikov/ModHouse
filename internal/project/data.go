package project

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
)

// DataProblems are the differences between the tables module.yaml declares initial_data
// for, those of schema.lock and the files of data/; none for a module without a lock.
func (m *Module) DataProblems() []string {
	if m.Lock == nil {
		return nil
	}
	var out []string
	declared := m.InitialData()
	for _, name := range declared {
		if m.Lock.Objects[name].InitialData == nil {
			out = append(out, "module "+m.Name+" declares initial_data of "+name+", schema.lock has none: run "+
				"schema dump")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Lock.Objects)) {
		lo := m.Lock.Objects[name]
		if lo.InitialData == nil {
			continue
		}
		if !slices.Contains(declared, name) {
			out = append(out, "schema.lock has initial data of "+name+", module "+m.Name+" does not declare it: run "+
				"schema dump")
		}
		if why := m.Data[name].broken(lo); why != "" {
			out = append(out, m.Name+"/"+DataPath(name)+" "+why)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Data)) {
		if m.Lock.Objects[name].InitialData == nil {
			out = append(out, m.Name+"/"+DataPath(name)+" belongs to no table with initial data")
		}
	}

	return out
}

// broken is why the file f, nil when there is none, is not the one lo was written with.
func (f *DataFile) broken(lo LockObject) string {
	if f == nil {
		return "is missing"
	}
	rows := bytes.Count(f.Content, []byte("\n"))
	switch {
	case f.Size > MaxDataBytes || rows > MaxDataRows:
		return fmt.Sprintf("is over the limit of %d rows and %d bytes", MaxDataRows, MaxDataBytes)
	case rows != lo.InitialData.Rows, DataDigest(lo.DDL, f.Content) != lo.InitialData.SHA256:
		return "does not match schema.lock: run schema dump"
	}

	return ""
}
