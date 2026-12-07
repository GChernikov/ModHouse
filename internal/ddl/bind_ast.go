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
  all:=map[string]string{}
  changed:=false
  serial:=0
  for _,address:=range slices.Sorted(maps.Keys(bound)){
   found:=slots[address]
   if len(found)!=1{return &BindError{Address:address}}
   slot:=found[0]
   if mask&&slot.value["field_type"]=="String"{
    switch slot.value["value"]{case "[HIDDEN]","<path>","<replica>","<db>":continue}
   }
   // Reuse ModHouse's template grammar only, not Places or its DDL parser.
   marked,local:=markPlaceholders(bound[address])
   remap:=map[string]string{}
   for _,old:=range slices.Sorted(maps.Keys(local)){
    var next string
    for {
     serial++
     if strings.HasPrefix(old,"'"){next=sqlfile.QuoteString(fmt.Sprintf("mh_ast_bind_%d",serial))}else{next=strconv.FormatInt(9138000000000000+int64(serial),10)}
     if !strings.Contains(target,next)&&!strings.Contains(marked,next)&&!strings.Contains(bound[address],next){break}
    }
    remap[old]=next
    all[next]=local[old]
   }
   marked=unmark(marked,remap)
   donor:="CREATE TABLE mh_ast_donor (id UInt64, d Date) ENGINE = MergeTree ORDER BY id "
   if slot.ttl{donor+="TTL "+marked}else{donor+="SETTINGS mh_ast_value = "+marked}
   d,err:=p.Parse(donor);if err!=nil{return fmt.Errorf("AST binding %s: %w",address,err)}
   ds:=astChild(d,"storage")
   var replacement astObj
   if slot.ttl{replacement=astChild(ds,"ttl_table")}else{
    changes:=astList(astChild(ds,"settings")["changes"])
    if len(changes)!=1{return fmt.Errorf("invalid AST binding")}
    replacement=astChild(astMap(changes[0]),"value")
   }
   if replacement==nil{return fmt.Errorf("missing AST binding")}
   slot.parent[slot.key]=replacement
   changed=true
  }
  if !changed{out=target;return nil}
  rendered,err:=p.Render(a);if err!=nil{return err}
  check,err=p.Parse(rendered);if err!=nil||!reflect.DeepEqual(a,check){return fmt.Errorf("AST mutation not stable")}
  counts:=map[string]int{}
  for _,t:=range sqlfile.LexCode(rendered){if _,ok:=all[t.Text];ok{counts[t.Text]++}}
  for k:=range all{if counts[k]!=1{return fmt.Errorf("AST marker missing or ambiguous")}}
  out=unmark(rendered,all)
  trimmed:=strings.TrimSpace(target)
  if strings.HasSuffix(trimmed,";")&&!strings.HasSuffix(strings.TrimSpace(out),";"){out+=";"}
  if strings.HasSuffix(target,"\n"){out+="\n"}
  return nil
 })
 return out,err
}
