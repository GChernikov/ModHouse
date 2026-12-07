package sqlfile

import (
 "strings"
 "testing"
)

func TestTemplateSourceRanges(t *testing.T){
 raw:="/* пример */ CREATE TABLE ${CH_DB}.t (d Date) ENGINE=MergeTree ORDER BY d TTL d + INTERVAL ${N} DAY SETTINGS a='${P}x' "
 st:=Statements(raw)[0]
 s:=prepareTemplate(st.Tokens,raw,true)
 start,end:=st.Tokens[0].Off,st.Tokens[len(st.Tokens)-1].End
 marked:=s.slice(start,end)
 if strings.Contains(marked,"${")||!strings.Contains(marked,"modhouse_placeholder_0.t"){t.Fatal(marked)}
 for _,e:=range s.edits{
  offset:=strings.Index(marked,e.text)
  if offset<0{t.Fatal("marker not found")}
  lo,hi,err:=s.originalRange(start,end,offset,offset+len(e.text))
  if err!=nil||lo!=e.off||hi!=e.end{t.Fatalf("range %d:%d, error %v, expected %d:%d",lo,hi,err,e.off,e.end)}
 }
}
