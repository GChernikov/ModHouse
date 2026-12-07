package sqlfile

import (
 "fmt"
 "strconv"
 "strings"

 "github.com/gchernikov/modhouse/internal/envsub"
)

type templateEdit struct{off,end int; text string}
type templateSource struct{
 raw string
 edits []templateEdit
}

// prepareTemplate is shared by lock formatting and AST inspection. The AST
// input additionally translates @on and qualified database identifiers.
// Those edits are source mapping only: the resulting SQL is never executed.
func prepareTemplate(toks []Token,raw string,ast bool)templateSource{
 s:=templateSource{raw:raw}
 prefix:="modhouse_placeholder_"
 for strings.Contains(raw,prefix){prefix+="x_"}
 base:=int64(9137000000000000)
 serial:=0
 for i:=0;i<len(toks);i++{
  t:=toks[i]
  end:=t.End
  _,n:=PlaceholderAt(toks,i)
  quoted:=t.IsQuoted()&&len(envsub.Scan(t.Text))>0
  if ast&&t.IsQuoted()&&strings.Contains(t.Text,"$"+"{"){quoted=true}
  if !quoted&&n==0{
   if ast&&t.Is("@")&&i+1<len(toks)&&toks[i+1].Is("on"){
    s.edits=append(s.edits,templateEdit{t.Off,toks[i+1].End," ON CLUSTER 'mh_ast_cluster' "});i++
   }
   continue
  }
  qualified:=ast&&n>0&&i+n+1<len(toks)&&toks[i+n].Is(".")&&toks[i+n+1].IsName()
  if n>0{end=toks[i+n-1].End;i+=n-1}
  var marker string
  for{
   if quoted||qualified{marker=prefix+strconv.Itoa(serial)}else{marker=strconv.FormatInt(base+int64(serial),10)}
   serial++
   if !strings.Contains(raw,marker){break}
  }
  if quoted{marker=QuoteString(marker)}
  s.edits=append(s.edits,templateEdit{t.Off,end,marker})
 }
 return s
}

// MarkTemplate returns valid SQL for formatting plus the exact source token
// text each temporary marker replaces. The AST mode is deliberately separate.
func MarkTemplate(raw string)(string,map[string]string){
 s:=prepareTemplate(LexCode(raw),raw,false)
 markers:=make(map[string]string,len(s.edits))
 for _,e:=range s.edits{markers[e.text]=raw[e.off:e.end]}
 return s.slice(0,len(raw)),markers
}

func(s templateSource) slice(off,end int)string{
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
func(s templateSource) originalRange(start,end,lo,hi int)(int,int,error){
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
