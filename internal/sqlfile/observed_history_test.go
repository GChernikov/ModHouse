package sqlfile

import (
 "reflect"
 "testing"
)

func TestObservedOtherKind(t *testing.T){
 raw:="CREATE LIVE VIEW IF NOT EXISTS lv AS SELECT 1; SELECT 1; DROP TABLE lv;"
 stmts:=Statements(raw)
 h:=NewObservedHistory()
 for i,ids:=range []map[string]string{{"lv":"uuid-lv"},{"lv":"uuid-lv"},{}}{
  l:=Located{Script:0,Statement:stmts[i]}
  if err:=h.Observe(l,raw,ids);err!=nil{t.Fatal(err)}
  want:=History([]Script{{Raw:raw[:stmts[i].Tokens[len(stmts[i].Tokens)-1].End]}})
  if !reflect.DeepEqual(h.Trace.Origins,want.Origins)||!reflect.DeepEqual(h.Trace.Gone,want.Gone){t.Fatalf("step %d mismatch",i)}
 }
}
func TestObservedOtherWithParameterRefused(t *testing.T){
 raw:="CREATE LIVE VIEW lv AS SELECT ${N}"
 h:=NewObservedHistory()
 if err:=h.Observe(Located{Statement:Statements(raw)[0]},raw,map[string]string{"lv":"uuid-lv"});err==nil{t.Fatal("unknown parameterized kind accepted")}
}
