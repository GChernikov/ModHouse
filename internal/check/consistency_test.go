package check

import (
	"testing"
	"testing/fstest"
)

func TestSameFiles(t *testing.T) {
	a := mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2"})
	for name, tc := range map[string]struct {
		b    fstest.MapFS
		same bool
	}{
		"same":    {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2"}), true},
		"edited":  {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "3"}), false},
		"added":   {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2", "m/z.sql": ""}), false},
		"removed": {mapFS(map[string]string{"m/x.sql": "1"}), false},
	} {
		if got, err := sameFiles(a, tc.b); err != nil || got != tc.same {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func mapFS(m map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for p, content := range m {
		fsys[p] = &fstest.MapFile{Data: []byte(content)}
	}

	return fsys
}
