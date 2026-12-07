//go:build astresearch

package sqlfile

import (
 "fmt"
 "os"
 "reflect"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
)

type historyNode = map[string]any
func hn(v any) historyNode { n,_:=v.(map[string]any);return n }
func hs(v any) string { s,_:=v.(string);return s }
func hl(v any) []any { l,_:=v.([]any);return l }
func hc(n historyNode,k string) historyNode {return hn(n[k])}
func hk(n historyNode) []any {return hl(n["children"])}
type historyEdit struct{off,end int; text string}
type historySource struct{
 raw string
 edits []historyEdit
 markers map[string]string
}
func newHistorySource(l Located,raw string)historySource{
 s:=historySource{raw:raw,markers:map[string]string{}}
 serial:=0
 for i:=0;i<len(l.Tokens);i++{
  t:=l.Tokens[i]
  end:=t.End
  quoted:=t.IsQuoted()&&strings.Contains(t.Text,"$"+"{")
  _,n:=PlaceholderAt(l.Tokens,i)
  if !quoted&&n==0{
   if t.Is("@")&&i+1<len(l.Tokens)&&l.Tokens[i+1].Is("on"){
    s.edits=append(s.edits,historyEdit{t.Off,l.Tokens[i+1].End," ON CLUSTER 'mh_ast_cluster' "});i++
   }
   continue
  }
  if n>0{end=l.Tokens[i+n-1].End;i+=n-1}
  var marker string
  for{
   serial++
   if quoted{marker=fmt.Sprintf("mh_history_slot_%d",serial)}else{marker=fmt.Sprintf("%d",int64(9139000000000000)+int64(serial))}
   if !strings.Contains(raw,marker){break}
  }
  s.markers[marker]=raw[t.Off:end]
  replacement:=marker
  if quoted{replacement=QuoteString(marker)}
  s.edits=append(s.edits,historyEdit{t.Off,end,replacement})
 }
 return s
}
func(s historySource) slice(off,end int)string{
 var b strings.Builder
 last:=off
 for _,e:=range s.edits{
  if e.off<off||e.end>end{continue}
  b.WriteString(s.raw[last:e.off]);b.WriteString(e.text);last=e.end
 }
 b.WriteString(s.raw[last:end]);return b.String()
}
// originalRange maps byte boundaries from the rewritten statement to the
// original script. A parser boundary inside a synthetic token is ambiguous.
func(s historySource) originalRange(start,end,lo,hi int)(int,int,error){
 boundary:=func(x int)(int,error){
  if x<0{return 0,fmt.Errorf("negative source offset")}
  src,dst:=start,0
  for _,e:=range s.edits{
   if e.end<=start||e.off>=end{continue}
   if e.off<src||e.end>end{return 0,fmt.Errorf("invalid source edit")}
   next:=dst+e.off-src
   if x<=next{return src+x-dst,nil}
   after:=next+len(e.text)
   if x<after{return 0,fmt.Errorf("source boundary inside synthetic token")}
   if x==after{return e.end,nil}
   dst,src=after,e.end
  }
  if x>dst+end-src{return 0,fmt.Errorf("source offset out of bounds")}
  return src+x-dst,nil
 }
 a,err:=boundary(lo);if err!=nil{return 0,0,err}
 b,err:=boundary(hi);if err!=nil{return 0,0,err}
 if a<start||b>end||b<=a{return 0,0,fmt.Errorf("invalid mapped source range")}
 return a,b,nil
}
func(s historySource) scalar(n historyNode)(string,bool,error){
 kind:=hs(n["field_type"])
 switch kind{case "String","UInt64","Int64","Float64","Bool","NumberLiteral":default:return "",false,nil}
 v:=fmt.Sprint(n["value"])
 if text,ok:=s.markers[v];ok{return text,true,nil}
 if strings.Contains(v,"$"+"{"){return "",false,fmt.Errorf("unmapped template literal")}
 if kind=="String"{v=QuoteString(v)}
 return v,true,nil
}

// AST determines ordered writes/resets. For scalar variables, uniquely marked
// source tokens preserve their original spelling. TTL still needs a source
// range from the legacy scanner: verify it against the AST, never guess.
func astHistoryWrites(o *Origin,l Located,raw string,create bool)error{
 return chast.WithParser(func(p chast.Parser)error{
  s:=newHistorySource(l,raw)
  start,end:=l.Tokens[0].Off,l.Tokens[len(l.Tokens)-1].End
  input:=s.slice(start,end)
  useRanges:=os.Getenv("MODHOUSE_AST_SPANS")=="1"
  var a historyNode
  var ranges []chast.SourceRange
  var err error
  if useRanges{a,ranges,err=p.ParseWithRanges(input)}else{a,err=p.Parse(input)}
  if err!=nil{return fmt.Errorf("AST history parse: %w",err)}
  if o.Places==nil{o.Places=map[string]Written{}}
  write:=func(address string,n historyNode)error{
   v,ok,err:=s.scalar(n);if err!=nil{return err}
   if ok{o.Places[address]=Written{Text:v,At:l}}
   return nil
  }
  command:=-1
  takeRange:=func(address string)(string,error){
   for i,r:=range ranges{
    if r.Address!=address||r.Command!=command{continue}
    lo,hi,err:=s.originalRange(start,end,r.Begin,r.End);if err!=nil{return "",err}
    ranges=append(ranges[:i],ranges[i+1:]...)
    return raw[lo:hi],nil
   }
   return "",fmt.Errorf("missing source range for %s command %d",address,command)
  }
  settings:=func(n historyNode)error{
   for _,v:=range hl(n["changes"]){
    c:=hn(v)
    if c["shorthand"]==true{continue}
    address:="setting."+hs(c["name"])
    if useRanges{
     text,err:=takeRange(address);if err!=nil{return err}
     // Preserve the established literal-only placement policy, not arbitrary expressions.
     _,ok,err:=s.scalar(hc(c,"value"));if err!=nil{return err}
     if ok{o.Places[address]=Written{Text:text,At:l}}
    }else if err:=write(address,hc(c,"value"));err!=nil{return err}
   }
   return nil
  }
  var ttlRanges []Place
  if !useRanges{for _,v:=range Places(l.Statement){if v.Address=="ttl"{ttlRanges=append(ttlRanges,v)}}}
  ttl:=func(n historyNode)error{
   if n==nil{return fmt.Errorf("missing AST TTL")}
   if useRanges{
    text,err:=takeRange("ttl");if err!=nil{return err}
    o.Places["ttl"]=Written{Text:text,At:l};o.StaleTTL=nil
    return nil
   }
   if len(ttlRanges)==0{return fmt.Errorf("missing source range for AST TTL")}
   r:=ttlRanges[0];ttlRanges=ttlRanges[1:]
   d,e:=p.Parse("CREATE TABLE mh_history_donor (id UInt64, d Date) ENGINE=MergeTree ORDER BY id TTL "+s.slice(r.Off,r.End))
   if e!=nil||!reflect.DeepEqual(n,hc(hc(d,"storage"),"ttl_table")){return fmt.Errorf("TTL source range does not match AST")}
   o.Places["ttl"]=Written{Text:raw[r.Off:r.End],At:l};o.StaleTTL=nil
   return nil
  }
  if create{
   if a["type"]!="CreateQuery"{return fmt.Errorf("unexpected CREATE AST")}
   storage:=hc(a,"storage");engine:=hc(storage,"engine")
   args:=hk(hc(engine,"arguments"))
   for _,i:=range EngineArgs(hs(engine["name"])){
    if i<len(args){v:=hn(args[i]);if v["type"]=="Literal"{if err:=write(fmt.Sprintf("engine.%d",i),hc(v,"value"));err!=nil{return err}}}
   }
   if err:=settings(hc(storage,"settings"));err!=nil{return err}
   if n:=hc(storage,"ttl_table");n!=nil{if err:=ttl(n);err!=nil{return err}}
   for _,v:=range hk(hc(hc(hc(a,"dictionary"),"source"),"elements")){
    pair:=hn(v);k:=strings.ToLower(hs(pair["first"]));n:=hc(pair,"second")
    if sourceKeys[k]&&n["type"]=="Literal"{if err:=write("source."+k,hc(n,"value"));err!=nil{return err}}
   }
  }else{
   if a["type"]!="AlterQuery"{return fmt.Errorf("unexpected ALTER AST")}
   for i,v:=range hk(hc(a,"command_list")){
    command=i
    c:=hn(v)
    switch c["command_type"]{
    case "MODIFY_SETTING":
     if err:=settings(hc(c,"settings_changes"));err!=nil{return err}
    case "RESET_SETTING":
     for _,v:=range hk(hc(c,"settings_resets")){
      name:=hs(hn(v)["name"]);if name==""{return fmt.Errorf("invalid reset setting")}
      delete(o.Places,"setting."+name);if o.Reset==nil{o.Reset=map[string]bool{}};o.Reset[name]=true
     }
    case "MODIFY_TTL":
     if err:=ttl(hc(c,"ttl"));err!=nil{return err}
    case "REMOVE_TTL":
     delete(o.Places,"ttl");o.StaleTTL=nil
    case "RENAME_COLUMN":
     name:=hs(hc(c,"column")["name"]);if name==""{return fmt.Errorf("missing rename column")}
     if w,ok:=o.Places["ttl"];ok{for _,t:=range LexCode(w.Text){if t.IsName()&&t.Value==name{o.StaleTTL=&l;break}}}
    }
   }
  }
  if len(ttlRanges)!=0{return fmt.Errorf("unconsumed TTL source range")}
  if useRanges&&len(ranges)!=0{return fmt.Errorf("unconsumed AST source ranges")}
  return nil
 })
}
func historyASTEnabled()bool{return os.Getenv("MODHOUSE_AST_HISTORY")=="1"}
func historyWrites(o *Origin,l Located,raw string,create bool)error{
 if historyASTEnabled(){return astHistoryWrites(o,l,raw,create)}
 legacyHistoryWrites(o,l,raw,create);return nil
}
