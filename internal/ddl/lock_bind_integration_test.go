//go:build integration

package ddl

import (
 "context"
 "strings"
 "testing"

 "github.com/gchernikov/modhouse/internal/chtest"
 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// LockEntry returns the lock entry of an object: entry, its canonical DDL (LockDDL), with
// the placeholders the history wrote at its places (Bind, masked values kept), formatted
// as canonical DDL: each placeholder is a marker while the server formats the entry (a
// string literal for a literal with a placeholder, a number for a bare one, as in
// INTERVAL ${N} DAY), and its text again after.
func legacyLockEntry(ctx context.Context, k *Canonicalizer, entry string, bound map[string]string) (string, error) {
	b, err := Bind(entry, bound, true)
	if err != nil || b == entry {
		return b, err
	}
	marked, markers := markPlaceholders(b)
	c, err := k.Canonical(ctx, strings.ReplaceAll(marked, "$${", "${"))
	if err != nil {
		return "", err
	}

	return unmark(LockDDL(c), markers), nil
}

func TestDirectLockBind(t *testing.T){
 env:=chtest.LoadEnv(t)
 ctx:=t.Context()
 db:=chtest.Database(t,env)
 k,err:=NewCanonicalizer(ctx,db,nil);if err!=nil{t.Fatal(err)}
 cases:=[]struct{name,raw string; bound map[string]string}{
  {"scalar","CREATE TABLE t (d Date) ENGINE=MergeTree ORDER BY d SETTINGS parts_to_throw_insert=300",map[string]string{"setting.parts_to_throw_insert":"${N}"}},
  {"ttl","CREATE TABLE t (d Date) ENGINE=MergeTree ORDER BY d TTL d + INTERVAL 2 DAY",map[string]string{"ttl":"d + INTERVAL ${N} DAY"}},
  {"ttl_multiline","CREATE TABLE t (d Date) ENGINE=MergeTree ORDER BY d TTL d + INTERVAL 2 DAY",map[string]string{"ttl":"d +\n INTERVAL ${N} DAY"}},
  {"ttl_function","CREATE TABLE t (d Date) ENGINE=MergeTree ORDER BY d TTL addDays(d,2)",map[string]string{"ttl":"addDays(d,${N})"}},
  {"ttl_comment","CREATE TABLE t (d Date) ENGINE=MergeTree ORDER BY d TTL addDays(d,2)",map[string]string{"ttl":"addDays(d, /* retention */ ${N})"}},
  {"kafka","CREATE TABLE t (s String) ENGINE=Kafka SETTINGS kafka_broker_list='localhost:9092', kafka_topic_list='orders',kafka_group_name='g', kafka_format='JSONEachRow'",map[string]string{"setting.kafka_broker_list":"'${BROKERS}'","setting.kafka_topic_list":"'${PREFIX}orders'"}},
 }
 for _,tc:=range cases{t.Run(tc.name,func(t *testing.T){
  c,err:=k.Canonical(ctx,tc.raw);if err!=nil{t.Fatal(err)}
  entry:=LockDDL(c)
  direct,err:=Bind(entry,tc.bound,true);if err!=nil{t.Fatal(err)}
  previous,err:=legacyLockEntry(ctx,k,entry,tc.bound);if err!=nil{t.Fatal(err)}
  hybrid,err:=LockEntry(ctx,k,entry,tc.bound);if err!=nil{t.Fatal(err)}
  t.Logf("LOCK_BIND direct_identical=%v hybrid_identical=%v multiline=%v",direct==previous,hybrid==previous,strings.Contains(direct,"\n"))
  if hybrid!=previous{t.Fatalf("hybrid changed canonical lock: %s vs %s",hybrid,previous)}
  // We require semantic equivalence after expansion, not identical layout.
  // This deliberately tests formatting that the old marker pass changed.
  expand:=func(v string)(string,error){return sqlfile.Expand(v,func(n string)(string,bool){
   switch n{case "N":if tc.name=="scalar"{return "300",true};return "2",true;case "BROKERS":return "localhost:9092",true;case "PREFIX":return "",true};return "",false
  })}
  for _,v:=range []string{direct,previous,hybrid}{
   expanded,err:=expand(v);if err!=nil{t.Fatal(err)}
   canonical,err:=k.Canonical(ctx,expanded);if err!=nil{t.Fatal(err)}
   same,err:=k.Same(ctx,c,canonical);if err!=nil||!same{t.Fatalf("semantic mismatch %v %v",same,err)}
  }
 })}
}
