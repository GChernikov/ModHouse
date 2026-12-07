//go:build astresearch

package sqlfile

import (
 "testing"
 "github.com/gchernikov/modhouse/internal/envsub"
)

func TestASTMisplacedChecked(t *testing.T){
 t.Setenv("MODHOUSE_AST_CONSUMERS","1")
 cases:=[]struct{sql string; count int; wantErr bool}{
  {"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert=${N}",0,false},
  {"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id COMMENT '${N}'",1,false},
  {"ALTER TABLE t ON CLUSTER 'c' MODIFY SETTING enable_block_number_column=${N}, enable_block_offset_column=${M}",0,false},
  {"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '${HOST}' PORT 9000 USER 'u' PASSWORD '${PW}' DB 'db' TABLE 't')) LAYOUT(HASHED()) LIFETIME(0)",0,false},
  {"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS a=${N},",1,true},
 }
 for _,c:=range cases{
  sts:=Statements(c.sql);if len(sts)!=1{t.Fatal("fixture is not one statement")}
  got,err:=MisplacedChecked(sts[0],c.sql,func(p envsub.Placeholder)bool{return p.Valid})
  if len(got)!=c.count||(err!=nil)!=c.wantErr{t.Errorf("%s: got %+v, error %v; want count=%d err=%v",c.sql,got,err,c.count,c.wantErr)}
 }
}
