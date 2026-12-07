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

func TestSpanBindEngineAndDictionary(t *testing.T){
 cases:=[]struct{target,want string; bound map[string]string}{
  {"CREATE TABLE k (s String) ENGINE=Kafka('same', 'same', 'same', 'JSONEachRow');\n","CREATE TABLE k (s String) ENGINE=Kafka('${BROKER}', 'same', '${GROUP}', 'JSONEachRow');\n",map[string]string{"engine.0":"'${BROKER}'","engine.2":"'${GROUP}'"}},
  {"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'same' PORT 9000 USER 'same' PASSWORD 'same' DB 'db' TABLE 'src')) LIFETIME(0) LAYOUT(HASHED())","CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '${HOST}' PORT 9000 USER 'same' PASSWORD '${PW}' DB 'db' TABLE 'src')) LIFETIME(0) LAYOUT(HASHED())",map[string]string{"source.host":"'${HOST}'","source.password":"'${PW}'"}},
 }
 for _,c:=range cases{
  got,err:=spanBind(c.target,c.bound,false)
  if err!=nil{t.Fatal(err)}
  if got!=c.want{t.Fatalf("got %q, want %q",got,c.want)}
 }
}
