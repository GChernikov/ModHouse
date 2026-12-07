package sqlfile

import (
 "fmt"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
)

// ASTInspection is the checked result of inspecting a DDL statement. Ranges
// refer to raw, not the temporary parser input.
type ASTInspection struct{
 Places []Place
 Engine,Source,Collection string
 Dictionary bool
 NestedSource bool
}

func InspectAST(st Statement,raw string)(ASTInspection,error){
 var out ASTInspection
 if len(st.Tokens)==0{return out,fmt.Errorf("empty DDL")}
 err:=chast.WithParser(func(p chast.Parser)error{
  a,pp,err:=inspectStatement(p,st,raw);if err!=nil{return err}
  for _,r:=range pp{out.Places=append(out.Places,r.Place)}
  if a["type"]!="CreateQuery"{return nil}
  eng:=hc(hc(a,"storage"),"engine")
  out.Engine=hs(eng["name"])
  args:=hk(hc(eng,"arguments"))
  if collectionEngines[out.Engine]&&len(args)>0{
   n:=hn(args[0])
   if n["type"]=="Identifier"{out.Collection=hs(n["name"])}
  }
  out.Dictionary=a["is_dictionary"]==true
  if out.Dictionary{
   s:=hc(hc(a,"dictionary"),"source")
   out.Source=strings.ToUpper(hs(s["name"]))
   for _,v:=range hk(hc(s,"elements")){
    pair:=hn(v);key:=strings.ToLower(hs(pair["first"]));n:=hc(pair,"second")
    if n["type"]!="Literal"&&n["type"]!="Identifier"{out.NestedSource=true}
    if key!="name"{continue}
    if n["type"]=="Identifier"{out.Collection=hs(n["name"])}
    if n["type"]=="Literal"{out.Collection=hs(hc(n,"value")["value"])}
   }
  }
  return nil
 })
 return out,err
}
func inspectStatement(p chast.Parser,st Statement,raw string)(historyNode,[]ASTPlace,error){
 if len(st.Tokens)==0{return nil,nil,fmt.Errorf("empty DDL")}
 source:=newHistorySource(Located{Statement:st},raw)
 start,end:=st.Tokens[0].Off,st.Tokens[len(st.Tokens)-1].End
 a,ranges,err:=p.ParseWithRanges(source.slice(start,end))
 if err!=nil{return nil,nil,fmt.Errorf("cannot inspect DDL AST")}
 places,err:=ASTPlaces(a,ranges);if err!=nil{return nil,nil,err}
 for i:=range places{
  lo,hi,err:=source.originalRange(start,end,places[i].Off,places[i].End)
  if err!=nil{return nil,nil,err}
  places[i].Off,places[i].End=lo,hi
 }
 return a,places,nil
}
