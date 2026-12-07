//go:build astresearch

package sqlfile

import (
 "reflect"
 "testing"

 "github.com/gchernikov/modhouse/internal/envsub"
)

func TestASTHistoryWrites(t *testing.T){
 cases:=[]struct{
  name string
  sql []string
  want map[string]string
  stale bool
  resets map[string]bool
 }{
  {"distinct bindings",[]string{"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}, parts_to_delay_insert = ${M}"},map[string]string{"setting.parts_to_throw_insert":"${N}","setting.parts_to_delay_insert":"${M}"},false,nil},
  {"last writer",[]string{"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}","ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}","ALTER TABLE t MODIFY SETTING parts_to_throw_insert = 300"},map[string]string{},false,nil},
  {"cluster multiple settings",[]string{"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id","ALTER TABLE t ON CLUSTER 'test' MODIFY SETTING enable_block_number_column = ${N}, enable_block_offset_column = ${M}"},map[string]string{"setting.enable_block_number_column":"${N}","setting.enable_block_offset_column":"${M}"},false,nil},
  {"reset",[]string{"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}","ALTER TABLE t RESET SETTING parts_to_throw_insert"},map[string]string{},false,map[string]bool{"parts_to_throw_insert":true}},
  {"composite string",[]string{"CREATE TABLE k (s String) ENGINE=Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = '${P}events', kafka_group_name = 'events'"},map[string]string{"setting.kafka_topic_list":"'${P}events'"},false,nil},
  {"dictionary replace",[]string{"CREATE OR REPLACE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'localhost' PORT 9000 USER 'default' PASSWORD '${PW}' DB '${CH_DB}' TABLE 't')) LIFETIME(0) LAYOUT(HASHED())"},map[string]string{"source.password":"'${PW}'","source.db":"'${CH_DB}'"},false,nil},
  {"TTL rename",[]string{"CREATE TABLE t (id UInt64, d Date) ENGINE=MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY","ALTER TABLE t RENAME COLUMN d TO d2"},map[string]string{"ttl":"d + INTERVAL ${N} DAY"},true,nil},
  {"TTL rewritten",[]string{"CREATE TABLE t (id UInt64, d Date) ENGINE=MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY","ALTER TABLE t RENAME COLUMN d TO d2, MODIFY TTL d2 + INTERVAL ${M} DAY"},map[string]string{"ttl":"d2 + INTERVAL ${M} DAY"},false,nil},
  {"TTL removed",[]string{"CREATE TABLE t (id UInt64, d Date) ENGINE=MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY","ALTER TABLE t REMOVE TTL"},map[string]string{},false,nil},
 }
 for _,c:=range cases{t.Run(c.name,func(t *testing.T){
  o:=&Origin{}
  for i,src:=range c.sql{
   sts:=Statements(src);if len(sts)!=1{t.Fatal("not one statement")}
   if err:=astHistoryWrites(o,Located{Statement:sts[0]},src,i==0);err!=nil{t.Fatal(err)}
  }
  got:=o.Placeholders(func(p envsub.Placeholder)bool{return p.Valid})
  if !reflect.DeepEqual(got,c.want){t.Errorf("bindings: got %v want %v",got,c.want)}
  if (o.StaleTTL!=nil)!=c.stale{t.Errorf("stale TTL: got %v want %v",o.StaleTTL!=nil,c.stale)}
  if !reflect.DeepEqual(o.Reset,c.resets){t.Errorf("resets: got %v want %v",o.Reset,c.resets)}
 })}
}

func TestASTHistoryQualifiedDatabase(t *testing.T){
 for _,sql:=range []string{
  "CREATE VIEW v AS SELECT k FROM ${CH_DB}.pv(n = 10)",
  "CREATE TABLE ${CH_DB}.t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS a = ${N}",
  "CREATE MATERIALIZED VIEW m TO out AS SELECT k FROM ${CH_DB}.pv(n = {n:UInt64})",
 }{
  sts:=Statements(sql);if len(sts)!=1{t.Fatal("fixture split")}
  o:=&Origin{}
  if err:=astHistoryWrites(o,Located{Statement:sts[0]},sql,true);err!=nil{t.Fatal(err)}
  if w,ok:=o.Places["setting.a"];ok&&w.Text!="${N}"{t.Fatal("setting text lost")}
 }
}
