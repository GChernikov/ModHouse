package ddl

import (
 "fmt"
 "maps"
 "reflect"
 "slices"

 "github.com/gchernikov/modhouse/internal/chast"
 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// One checked range backend for all eligible object bindings.
func spanBind(target string,bound map[string]string,mask bool)(string,error){
 if len(bound)==0{return target,nil}
 var out string
 err:=chast.WithParser(func(p chast.Parser)error{
  a,ranges,err:=p.ParseWithRanges(target);if err!=nil{return err}
  places,err:=sqlfile.ASTPlaces(a,ranges);if err!=nil{return err}
  slots:=map[string][]sqlfile.ASTPlace{}
  for _,r:=range places{if r.Command==-1{slots[r.Address]=append(slots[r.Address],r)}}
  var rawEdits,markedEdits []edit
  for _,address:=range slices.Sorted(maps.Keys(bound)){
   found:=slots[address]
   if len(found)!=1{return &BindError{Address:address}}
   slot:=found[0]
   if mask&&masked(target[slot.Off:slot.End]){continue}
   marked,_:=markPlaceholders(bound[address])
   donor:="CREATE TABLE mh_span_donor (id UInt64,d Date) ENGINE=MergeTree ORDER BY id "
   if address=="ttl"{donor+="TTL "+marked}else{donor+="SETTINGS mh_span_value = "+marked}
   d,err:=p.Parse(donor);if err!=nil{return err}
   storage:=spanChild(d,"storage")
   var v map[string]any
   if address=="ttl"{v=spanChild(storage,"ttl_table")}else{
    changes:=spanList(spanChild(storage,"settings")["changes"])
    if len(changes)!=1{return fmt.Errorf("invalid donor setting")}
    v=spanChild(spanMap(changes[0]),"value")
   }
   if v==nil{return fmt.Errorf("missing donor value")}
   slot.Parent[slot.Key]=v
   rawEdits=append(rawEdits,edit{slot.Off,slot.End,bound[address]})
   markedEdits=append(markedEdits,edit{slot.Off,slot.End,marked})
  }
  slices.SortFunc(rawEdits,func(a,b edit)int{return a.off-b.off})
  slices.SortFunc(markedEdits,func(a,b edit)int{return a.off-b.off})
  for i:=1;i<len(rawEdits);i++{if rawEdits[i-1].end>rawEdits[i].off{return fmt.Errorf("overlapping spans")}}
  check,err:=p.Parse(apply(target,markedEdits))
  if err!=nil||!reflect.DeepEqual(a,check){return fmt.Errorf("span mutation changed unintended AST")}
  out=apply(target,rawEdits)
  return nil
 })
 return out,err
}

func spanMap(v any)map[string]any{m,_:=v.(map[string]any);return m}
func spanChild(a map[string]any,k string)map[string]any{return spanMap(a[k])}
func spanList(v any)[]any{a,_:=v.([]any);return a}

func Bind(target string,bound map[string]string,mask bool)(string,error){return spanBind(target,bound,mask)}
