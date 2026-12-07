package sqlfile

import (
 "fmt"
 "strings"

 "github.com/gchernikov/modhouse/internal/chast"
)

type historyEdit struct{off,end int; text string}
type historySource struct{
 raw string
 edits []historyEdit
}
func newHistorySource(l Located,raw string)historySource{
 s:=historySource{raw:raw}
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
  // A bare template before a qualified object name must stand for an
  // identifier, not a numeric literal (e.g. the configured database variable).
  qualified:=n>0&&i+n+1<len(l.Tokens)&&l.Tokens[i+n].Is(".")&&l.Tokens[i+n+1].IsName()
  if n>0{end=l.Tokens[i+n-1].End;i+=n-1}
  var marker string
  for{
   serial++
   if quoted||qualified{marker=fmt.Sprintf("mh_history_slot_%d",serial)}else{marker=fmt.Sprintf("%d",int64(9139000000000000)+int64(serial))}
   if !strings.Contains(raw,marker){break}
  }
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
// History uses only the checked source-range adapter. No render or legacy
// Places retry; lifecycle handling remains in the existing state machine.
func astHistoryWrites(o *Origin,l Located,raw string,create bool)error{
 return chast.WithParser(func(p chast.Parser)error{
  s:=newHistorySource(l,raw)
  start,end:=l.Tokens[0].Off,l.Tokens[len(l.Tokens)-1].End
  a,ranges,err:=p.ParseWithRanges(s.slice(start,end))
  if err!=nil{return fmt.Errorf("AST history parse: %w",err)}
  if create&&a["type"]!="CreateQuery"||!create&&a["type"]!="AlterQuery"{return fmt.Errorf("unexpected history AST")}
  places,err:=ASTPlaces(a,ranges);if err!=nil{return err}
  if o.Places==nil{o.Places=map[string]Written{}}
  write:=func(command int)error{
   for _,r:=range places{
    if r.Command!=command{continue}
    lo,hi,err:=s.originalRange(start,end,r.Off,r.End);if err!=nil{return err}
    o.Places[r.Address]=Written{Text:raw[lo:hi],At:l}
    if r.Address=="ttl"{o.StaleTTL=nil}
   }
   return nil
  }
  if create{return write(-1)}
  for i,v:=range hk(hc(a,"command_list")){
   c:=hn(v)
   if err:=write(i);err!=nil{return err}
   switch c["command_type"]{
   case "RESET_SETTING":
    for _,v:=range hk(hc(c,"settings_resets")){
     name:=hs(hn(v)["name"]);if name==""{return fmt.Errorf("invalid reset setting")}
     delete(o.Places,"setting."+name);if o.Reset==nil{o.Reset=map[string]bool{}};o.Reset[name]=true
    }
   case "REMOVE_TTL":
    delete(o.Places,"ttl");o.StaleTTL=nil
   case "RENAME_COLUMN":
    name:=hs(hc(c,"column")["name"]);if name==""{return fmt.Errorf("missing rename column")}
    if w,ok:=o.Places["ttl"];ok{for _,t:=range LexCode(w.Text){if t.IsName()&&t.Value==name{o.StaleTTL=&l;break}}}
   }
  }
  return nil
 })
}
func historyWrites(o *Origin,l Located,raw string,create bool)error{return astHistoryWrites(o,l,raw,create)}
