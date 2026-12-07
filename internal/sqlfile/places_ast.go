//go:build astresearch

package sqlfile

import (
 "fmt"
 "slices"
 "strconv"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
)

type historyNode = map[string]any
func hn(v any) historyNode { n,_:=v.(map[string]any);return n }
func hs(v any) string { s,_:=v.(string);return s }
func hl(v any) []any { l,_:=v.([]any);return l }
func hc(n historyNode,k string) historyNode {return hn(n[k])}
func hk(n historyNode) []any {return hl(n["children"])}
func astScalar(v historyNode)bool{
 switch v["field_type"]{case "String","UInt64","Int64","Float64","Bool","NumberLiteral":return true}
 return false
}

// ASTPlace associates an eligible structural occurrence with its exact input
// byte range. Parent/Key identify its mutable value for independent AST proof.
type ASTPlace struct{
 Place
 Command int
 Parent map[string]any
 Key string
}
type astOccurrence struct{
 address string
 command int
 parent historyNode
 key string
}

// ASTPlaces is the shared policy adapter for history and Bind. Parser ranges
// may describe more nodes than ModHouse permits; filter by actual AST context.
// Require one range per eligible occurrence, including repeated names.
func ASTPlaces(a map[string]any,ranges []chast.SourceRange)([]ASTPlace,error){
 var occurrences []astOccurrence
 put:=func(address string,command int,parent historyNode,key string){
  if hc(parent,key)!=nil{occurrences=append(occurrences,astOccurrence{address,command,parent,key})}
 }
 settings:=func(n historyNode,command int){
  for _,v:=range hl(n["changes"]){
   c:=hn(v)
   if c["shorthand"]!=true&&astScalar(hc(c,"value")){put("setting."+hs(c["name"]),command,c,"value")}
  }
 }
 switch a["type"]{
 case "CreateQuery":
  if a["attach"]==true||a["is_ordinary_view"]==true||a["is_materialized_view"]==true{return nil,nil}
  storage:=hc(a,"storage");engine:=hc(storage,"engine")
  args:=hk(hc(engine,"arguments"))
  for _,i:=range EngineArgs(hs(engine["name"])){
   if i>=len(args){continue}
   n:=hn(args[i]);if n["type"]=="Literal"&&astScalar(hc(n,"value")){put("engine."+strconv.Itoa(i),-1,n,"value")}
  }
  settings(hc(storage,"settings"),-1)
  put("ttl",-1,storage,"ttl_table")
  for _,v:=range hk(hc(hc(hc(a,"dictionary"),"source"),"elements")){
   pair:=hn(v);key:=strings.ToLower(hs(pair["first"]));n:=hc(pair,"second")
   if sourceKeys[key]&&n["type"]=="Literal"&&astScalar(hc(n,"value")){put("source."+key,-1,n,"value")}
  }
 case "AlterQuery":
  for i,v:=range hk(hc(a,"command_list")){
   c:=hn(v)
   switch c["command_type"]{
   case "MODIFY_SETTING":settings(hc(c,"settings_changes"),i)
   case "MODIFY_TTL":put("ttl",i,c,"ttl")
   }
  }
 }
 type id struct{address string; command int}
 byID:=map[id][]chast.SourceRange{}
 for _,r:=range ranges{
  address:=r.Address
  if strings.HasPrefix(address,"source."){address=strings.ToLower(address)}
  k:=id{address,r.Command}
  byID[k]=append(byID[k],r)
 }
 var out []ASTPlace
 consumed:=map[id]bool{}
 for _,o:=range occurrences{
  k:=id{o.address,o.command}
  rr:=byID[k]
  if len(rr)==0{return nil,fmt.Errorf("missing range for %s command %d",o.address,o.command)}
  r:=rr[0];byID[k]=rr[1:];consumed[k]=true
  out=append(out,ASTPlace{Place:Place{Address:o.address,Off:r.Begin,End:r.End},Command:o.command,Parent:o.parent,Key:o.key})
 }
 for k:=range consumed{if len(byID[k])!=0{return nil,fmt.Errorf("extra ranges for %s command %d",k.address,k.command)}}
 slices.SortFunc(out,func(a,b ASTPlace)int{return a.Off-b.Off})
 for i:=1;i<len(out);i++{if out[i-1].End>out[i].Off{return nil,fmt.Errorf("overlapping AST ranges")}}
 return out,nil
}
