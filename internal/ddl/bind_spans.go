//go:build astresearch

package ddl

import (
 "fmt"
 "maps"
 "reflect"
 "slices"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
)

// First span experiment covers settings and TTL. Other address classes still
// use the separately tested render backend, never a fallback after failure.
func spanBind(target string,bound map[string]string,mask bool)(string,error){
 if len(bound)==0{return target,nil}
 for a:=range bound{if a!="ttl"&&!strings.HasPrefix(a,"setting."){return astBind(target,bound,mask)}}
 var out string
 err:=chast.WithParser(func(p chast.Parser)error{
  a,ranges,err:=p.ParseWithRanges(target);if err!=nil{return err}
  slots:=astSlots(a)
  var rawEdits,markedEdits []edit
  for _,address:=range slices.Sorted(maps.Keys(bound)){
   found:=slots[address]
   if len(found)!=1{return &BindError{Address:address}}
   slot:=found[0]
   var hits []chast.SourceRange
   for _,r:=range ranges{if r.Address==address&&r.Command==-1{hits=append(hits,r)}}
   if len(hits)!=1{return fmt.Errorf("missing or ambiguous span: %s",address)}
   r:=hits[0]
   if mask&&masked(target[r.Begin:r.End]){continue}
   marked,_:=markPlaceholders(bound[address])
   donor:="CREATE TABLE mh_span_donor (id UInt64,d Date) ENGINE=MergeTree ORDER BY id "
   if slot.ttl{donor+="TTL "+marked}else{donor+="SETTINGS mh_span_value = "+marked}
   d,err:=p.Parse(donor);if err!=nil{return err}
   storage:=astChild(d,"storage")
   var v astObj
   if slot.ttl{v=astChild(storage,"ttl_table")}else{
    changes:=astList(astChild(storage,"settings")["changes"])
    if len(changes)!=1{return fmt.Errorf("invalid donor setting")}
    v=astChild(astMap(changes[0]),"value")
   }
   if v==nil{return fmt.Errorf("missing donor value")}
   slot.parent[slot.key]=v
   rawEdits=append(rawEdits,edit{r.Begin,r.End,bound[address]})
   markedEdits=append(markedEdits,edit{r.Begin,r.End,marked})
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
