//go:build astresearch

package ddl

import "testing"

func TestSpanBindPreservesUnrelatedText(t *testing.T){
 t.Setenv("MODHOUSE_AST_SPANS","1")
 target:="/* пример */ CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id\nTTL d + INTERVAL /* keep */ 30 DAY\nSETTINGS parts_to_throw_insert = 001, parts_to_delay_insert = 001;\n"
 want:="/* пример */ CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id\nTTL d + INTERVAL /* author */ ${DAYS} DAY\nSETTINGS parts_to_throw_insert = ${LIMIT}, parts_to_delay_insert = 001;\n"
 got,err:=spanBind(target,map[string]string{"ttl":"d + INTERVAL /* author */ ${DAYS} DAY","setting.parts_to_throw_insert":"${LIMIT}"},false)
 if err!=nil{t.Fatal(err)}
 if got!=want{t.Fatalf("got %q, want %q",got,want)}
}
func TestSpanBindRefusesDuplicateSetting(t *testing.T){
 _,err:=spanBind("CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS a=1,a=2",map[string]string{"setting.a":"${A}"},false)
 if err==nil{t.Fatal("duplicate accepted")}
}
