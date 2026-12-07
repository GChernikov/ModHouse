package ddl

import "testing"

func TestLocalASTComparison(t *testing.T) {
 table := func(expr string) string { return "CREATE TABLE t (id UInt64 DEFAULT "+expr+") ENGINE=MergeTree ORDER BY id" }
 setting := func(v string) string { return "CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS max_bytes_to_merge_at_max_space_in_pool="+v }
 url := func(v string) string { return "CREATE TABLE t (id UInt64) ENGINE=URL('https://example.invalid/?token="+v+"','CSV')" }
 cases := []struct{name,a,b string; same bool}{
  {"redundant parentheses",table("(1 + 2)"),table("1 + 2"),true},
  {"changed grouping",table("(1 + 2) * 3"),table("1 + (2 * 3)"),false},
  {"changed setting",setting("1000"),setting("2000"),false},
  {"uint64 precision",setting("18446744073709551615"),setting("18446744073709551614"),false},
  {"distinct URL token",url("synthetic-a"),url("synthetic-b"),false},
  {"identical URL token",url("synthetic-a"),url("synthetic-a"),true},
 }
 for _,c:=range cases{t.Run(c.name,func(t *testing.T){
  got,err:=sameLocalAST(c.a,c.b)
  if err!=nil||got!=c.same{t.Fatalf("got %v, error %v; want %v",got,err,c.same)}
 })}
 if _,err:=sameLocalAST("CREATE TABLE broken (","CREATE TABLE broken (");err==nil{t.Fatal("invalid AST accepted")}
}
