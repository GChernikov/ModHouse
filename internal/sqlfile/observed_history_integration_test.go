//go:build integration

package sqlfile_test

import (
 "context"
 "database/sql"
 "maps"
 "reflect"
 "strings"
 "testing"
 "time"

 "github.com/gchernikov/modhouse/internal/chtest"
 "github.com/gchernikov/modhouse/internal/runner"
 "github.com/gchernikov/modhouse/internal/sqlfile"
 "github.com/gchernikov/modhouse/internal/state"
)

type observedObject struct{ id,ddl string }
func observedCatalog(ctx context.Context,c *sql.Conn)(map[string]observedObject,error){
 rows,err:=c.QueryContext(ctx,`SELECT name,toString(uuid),create_table_query FROM system.tables WHERE database=currentDatabase() AND NOT is_temporary AND NOT startsWith(name,'.') ORDER BY name`)
 if err!=nil{return nil,err};defer rows.Close()
 out:=map[string]observedObject{}
 for rows.Next(){var name string;var o observedObject;if err:=rows.Scan(&name,&o.id,&o.ddl);err!=nil{return nil,err};out[name]=o}
 return out,rows.Err()
}

func TestExecutionProvenance(t *testing.T){runExecutionProvenance(t,false)}
func TestReplicatedExecutionProvenance(t *testing.T){runExecutionProvenance(t,true)}
func runExecutionProvenance(t *testing.T,replicated bool){
 env:=chtest.LoadEnv(t)
 if env.IsReplicated()!=replicated{t.Skip("other topology")}
 db:=chtest.Database(t,env)
 on:=env.OnCluster()
 permanently:=""
 if replicated{permanently=" PERMANENTLY"}
 base:=func(name,value string)string{return "CREATE TABLE IF NOT EXISTS "+name+on+" (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert="+value}
 lines:=[]string{
  base("a","${A}"),
  base("b","${B}"),
  base("a","${B}"), // actual CREATE IF NOT EXISTS no-op
  "ALTER TABLE a"+on+" MODIFY SETTING parts_to_throw_insert=${B}", // same concrete value, different provenance
  "RENAME TABLE a TO c"+on,
  "EXCHANGE TABLES c AND b"+on,
  "ALTER TABLE b"+on+" MODIFY SETTING parts_to_throw_insert=300", // removes parameter with same value
  "CREATE TABLE IF NOT EXISTS copy"+on+" AS c",
  "DETACH TABLE c"+on+permanently,
  "ATTACH TABLE c"+on,
  "DROP TABLE IF EXISTS b"+on+" SYNC",
  base("b","${A}"),
  "CREATE OR REPLACE TABLE b"+on+" (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS parts_to_throw_insert=${B}",
  "ALTER TABLE b"+on+" RESET SETTING parts_to_throw_insert",
  "ALTER TABLE b"+on+" ADD COLUMN x UInt8",
 }
 raw:=strings.Join(lines,";\n")+";"
 prepared,err:=sqlfile.Prepare(raw,func(n string)(string,bool){return "300",n=="A"||n=="B"})
 if err!=nil{t.Fatal(err)}
 stmts:=sqlfile.Statements(raw)
 tracker:=sqlfile.NewObservedHistory()
 prev:=map[string]observedObject{}
 var readTime time.Duration
 var count int
 var sameVisible bool
 rn:=&runner.Runner{DB:db,State:state.New(db,state.Config{Database:"scratch"})}
 rn.AfterStatement=func(ctx context.Context,c *sql.Conn,_ string,i int,source string,section sqlfile.Section)error{
  started:=time.Now()
  now,err:=observedCatalog(ctx,c)
  readTime+=time.Since(started);count++
  if err!=nil{return err}
  st:=stmts[i-1]
  l:=sqlfile.Located{Script:0,Statement:st}
  if source!=raw||section!=sqlfile.Up{t.Fatal("source statement mismatch")}
  ids:=map[string]string{}
  for name,o:=range now{ids[name]=o.id}
  if i==3||i==4||i==7{
   same:=reflect.DeepEqual(prev,now)
   t.Logf("step %d: metadata identical=%v",i,same)
   if i==4{sameVisible=same}
  }
  if i==5&&prev["a"].id!=now["c"].id{t.Error("rename changed UUID")}
  if i==6&&(prev["c"].id!=now["b"].id||prev["b"].id!=now["c"].id){t.Error("exchange did not swap UUIDs")}
  if i==10{t.Logf("attach returned UUID %s",now["c"].id)}
  if err:=tracker.Observe(l,raw,ids);err!=nil{return err}
  prefix:=raw[:st.Tokens[len(st.Tokens)-1].End]
  want:=sqlfile.History([]sqlfile.Script{{Raw:prefix}})
  if !reflect.DeepEqual(tracker.Trace.Origins,want.Origins){
   for name,o:=range want.Origins{if !reflect.DeepEqual(tracker.Trace.Origins[name],o){t.Errorf("step %d object %s: observed origin differs from lexical baseline",i,name)}}
   for name:=range tracker.Trace.Origins{if want.Origins[name]==nil{t.Errorf("step %d unexpected origin %s",i,name)}}
  }
  if !maps.EqualFunc(tracker.Trace.Gone,want.Gone,func(a,b sqlfile.Located)bool{return reflect.DeepEqual(a,b)}){t.Errorf("step %d gone map differs",i)}
  prev=now
  return nil
 }
 if err:=rn.Exec(t.Context(),runner.Script{Name:"probe.sql",SQL:prepared,Source:raw});err!=nil{t.Fatal(err)}
 t.Logf("PROVENANCE snapshots=%d total=%s mean=%s same-visible-write=%v",count,readTime,readTime/time.Duration(count),sameVisible)
}

 // A refreshable MV may perform its own lifecycle operations asynchronously.
 // Record actual identities before/after a forced refresh, without relying on
 // the lexical history oracle or assuming that a swap must happen.
 func TestExecutionRMVIdentity(t *testing.T){
  env:=chtest.LoadEnv(t)
  if env.IsCluster()||env.IsReplicated(){t.Skip("single server probe")}
  ctx:=t.Context()
  db:=chtest.Database(t,env)
  c,err:=db.Conn(ctx);if err!=nil{t.Fatal(err)};defer c.Close()
  for _,q:=range []string{
   "CREATE TABLE dst (id UInt64) ENGINE=MergeTree ORDER BY id",
   "CREATE MATERIALIZED VIEW rv REFRESH EVERY 1 HOUR TO dst EMPTY AS SELECT toUInt64(1) AS id",
  }{if _,err:=c.ExecContext(ctx,q);err!=nil{t.Fatal(err)}}
  before,err:=observedCatalog(ctx,c);if err!=nil{t.Fatal(err)}
  for _,q:=range []string{"SYSTEM REFRESH VIEW rv","SYSTEM WAIT VIEW rv"}{if _,err:=c.ExecContext(ctx,q);err!=nil{t.Fatal(err)}}
  after,err:=observedCatalog(ctx,c);if err!=nil{t.Fatal(err)}
  t.Logf("RMV_IDENTITY target_uuid_changed=%v view_uuid_changed=%v before_count=%d after_count=%d",before["dst"].id!=after["dst"].id,before["rv"].id!=after["rv"].id,len(before),len(after))
  var n uint64
  if err:=c.QueryRowContext(ctx,"SELECT count() FROM dst").Scan(&n);err!=nil||n!=1{t.Fatalf("refresh result: rows=%d error=%v",n,err)}
 }
