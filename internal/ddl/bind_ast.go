//go:build astresearch

package ddl

import (
 "fmt"
 "maps"
 "reflect"
 "slices"
 "strconv"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
 "github.com/gchernikov/modhouse/internal/sqlfile"
)

type astObj = map[string]any
func astMap(v any) astObj { m,_:=v.(map[string]any);return m }
func astText(v any) string { s,_:=v.(string);return s }
func astList(v any) []any { a,_:=v.([]any);return a }
func astChild(a astObj,k string)astObj{return astMap(a[k])}
func astChildren(a astObj)[]any{return astList(a["children"])}
func astField(v astObj)bool{
 switch v["field_type"]{case "String","UInt64","Int64","Float64","Bool","NumberLiteral":return true}
 return false
}

type astSlot struct{ parent astObj; key string; value astObj; ttl bool }
func astSlots(a astObj)map[string][]astSlot{
 out:=map[string][]astSlot{}
 put:=func(address string,parent astObj,key string,ttl bool){
  if v:=astChild(parent,key);v!=nil{out[address]=append(out[address],astSlot{parent,key,v,ttl})}
 }
 if a["type"]!="CreateQuery"||a["attach"]==true||a["is_ordinary_view"]==true||a["is_materialized_view"]==true{return out}
 s:=astChild(a,"storage")
 e:=astChild(s,"engine")
 args:=astChildren(astChild(e,"arguments"))
 for _,i:=range sqlfile.EngineArgs(astText(e["name"])){
  if i>=len(args){continue}
  n:=astMap(args[i])
  if n["type"]=="Literal"&&astField(astChild(n,"value")){put("engine."+strconv.Itoa(i),n,"value",false)}
 }
 for _,v:=range astList(astChild(s,"settings")["changes"]){
  c:=astMap(v)
  if c["shorthand"]!=true&&astField(astChild(c,"value")){put("setting."+astText(c["name"]),c,"value",false)}
 }
 put("ttl",s,"ttl_table",true)
 source:=astChild(astChild(a,"dictionary"),"source")
 for _,v:=range astChildren(astChild(source,"elements")){
  pair:=astMap(v); key:=strings.ToLower(astText(pair["first"]))
  switch key{case "host","port","user","password","db","url":
   n:=astChild(pair,"second")
   if n["type"]=="Literal"&&astField(astChild(n,"value")){put("source."+key,n,"value",false)}
  }
 }
 return out
}

// Bind is replaced only under astresearch. The original lexer remains available
// as an independent oracle. No fallback is used in render mode.
func astBind(target string,bound map[string]string,mask bool)(string,error){
 if len(bound)==0{return target,nil}
 var out string
 err:=chast.WithParser(func(p chast.Parser)error{
  a,err:=p.Parse(strings.TrimSpace(target));if err!=nil{return fmt.Errorf("AST target: %w",err)}
  // A whole-tree render can change unrelated syntax. Reject an unstable input.
  initial,err:=p.Render(a);if err!=nil{return err}
  check,err:=p.Parse(initial);if err!=nil||!reflect.DeepEqual(a,check){return fmt.Errorf("AST input not stable")}
  slots:=astSlots(a)
  // Parse the author's entire slot as written, but render a unique marker
  // for the whole slot, not a marker for each variable. This preserves the
  // author's expression spelling (INTERVAL vs toIntervalDay, etc.) without
  // reproducing the grammar or inferring source offsets.
  type replacement struct{slot astSlot; node astObj}
  var replacements []replacement
  rawText:=map[string]string{}
  markedText:=map[string]string{}
  serial:=0
  donorValue:=func(slot astSlot, text string)(astObj,error){
   donor:="CREATE TABLE mh_ast_donor (id UInt64, d Date) ENGINE = MergeTree ORDER BY id "
   if slot.ttl{donor+="TTL "+text}else{donor+="SETTINGS mh_ast_value = "+text}
   d,err:=p.Parse(donor);if err!=nil{return nil,err}
   ds:=astChild(d,"storage")
   if slot.ttl{
    if v:=astChild(ds,"ttl_table");v!=nil{return v,nil}
   }else{
    changes:=astList(astChild(ds,"settings")["changes"])
    if len(changes)==1{
     if v:=astChild(astMap(changes[0]),"value");v!=nil{return v,nil}
    }
   }
   return nil,fmt.Errorf("missing AST binding")
  }
  for _,address:=range slices.Sorted(maps.Keys(bound)){
   found:=slots[address]
   if len(found)!=1{return &BindError{Address:address}}
   slot:=found[0]
   if mask&&slot.value["field_type"]=="String"{
    switch slot.value["value"]{case "[HIDDEN]","<path>","<replica>","<db>":continue}
   }
   marked,_:=markPlaceholders(bound[address])
   node,err:=donorValue(slot,marked);if err!=nil{return fmt.Errorf("AST binding %s: %w",address,err)}
   var marker string
   for {
    serial++
    marker=sqlfile.QuoteString(fmt.Sprintf("mh_ast_whole_slot_%d",serial))
    if !strings.Contains(target,marker)&&!strings.Contains(marked,marker)&&!strings.Contains(bound[address],marker){break}
   }
   markerNode,err:=donorValue(slot,marker);if err!=nil{return fmt.Errorf("AST slot marker %s: %w",address,err)}
   rawText[marker]=bound[address]
   markedText[marker]=marked
   replacements=append(replacements,replacement{slot,markerNode})
   slot.parent[slot.key]=node
  }
  if len(replacements)==0{out=target;return nil}
  // Snapshot the intended complete AST before replacing slots with markers.
  expectedSQL,err:=p.Render(a);if err!=nil{return err}
  expected,err:=p.Parse(expectedSQL);if err!=nil||!reflect.DeepEqual(a,expected){return fmt.Errorf("AST mutation not stable")}
  for _,r:=range replacements{r.slot.parent[r.slot.key]=r.node}
  rendered,err:=p.Render(a);if err!=nil{return err}
  check,err=p.Parse(rendered);if err!=nil||!reflect.DeepEqual(a,check){return fmt.Errorf("AST marker tree not stable")}
  counts:=map[string]int{}
  for _,t:=range sqlfile.LexCode(rendered){if _,ok:=rawText[t.Text];ok{counts[t.Text]++}}
  for k:=range rawText{if counts[k]!=1{return fmt.Errorf("AST slot marker missing or ambiguous")}}
  // Prove that splicing complete original slot text (temporarily replacing
  // ModHouse placeholders for parsing) yields exactly the intended AST.
  restored,err:=p.Parse(unmark(rendered,markedText))
  if err!=nil||!reflect.DeepEqual(expected,restored){return fmt.Errorf("AST slot text changed intended tree")}
  out=unmark(rendered,rawText)
  trimmed:=strings.TrimSpace(target)
  if strings.HasSuffix(trimmed,";")&&!strings.HasSuffix(strings.TrimSpace(out),";"){out+=";"}
  if strings.HasSuffix(target,"\n"){out+="\n"}
  return nil
 })
 return out,err
}
