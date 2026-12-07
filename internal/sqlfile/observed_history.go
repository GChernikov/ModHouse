package sqlfile

import (
 "fmt"
 "maps"
)

// ObservedHistory is a scratch-only experiment: object identity and name
// changes come from system.tables, not a reimplementation of RENAME/EXCHANGE.
// Only the semantic parts of Origin (explicit writers, copying, reset and
// source text) are reused. The caller supplies complete local snapshots.
type ObservedHistory struct {
 Trace *Trace
 ids map[string]string // name -> UUID, prior observation
 archive map[string]*Origin // detached object identities only
}

func NewObservedHistory()*ObservedHistory{
 return &ObservedHistory{Trace:&Trace{Origins:map[string]*Origin{},Gone:map[string]Located{}},ids:map[string]string{},archive:map[string]*Origin{}}
}

func (h *ObservedHistory) Observe(l Located,raw string,after map[string]string)error{
 // Validate identities before touching the ledger. Ordinary databases or
 // objects with a nil UUID cannot use this backend.
 previous:=map[string]string{}
 seen:=map[string]bool{}
 for name,id:=range h.ids{previous[id]=name}
 for _,id:=range after{
  if id==""||id=="00000000-0000-0000-0000-000000000000"||seen[id]{return fmt.Errorf("missing or duplicate object identity")}
  seen[id]=true
 }
 before:=h.Trace.Origins
 next:=map[string]*Origin{}
 st:=l.Statement
 create,created:=ParseCreate(st)
 alter,definesAlter,altered:=alterOf(st)
 for name,id:=range after{
  oldName,existed:=previous[id]
  origin:=before[oldName]
  switch{
  case st.Keyword(0)==kwCreate&&created&&name==create.Name&&(!existed||!create.IfNotExists||create.OrReplace):
   origin=h.Trace.created(l,create,raw)
  case st.Keyword(0)==kwReplace&&!existed:
   origin=&Origin{Definition:l}
   if _,_,last,ok:=objectNameAt(st,2);ok{h.Trace.copies(origin,asSource(st,st.Tokens[last].End))}
  case st.Keyword(0)==kwAttach&&!existed:
   origin=h.archive[id]
   if defines(st)||origin==nil{origin=&Origin{Definition:l}}
   delete(h.archive,id)
  case !existed:
   // Unknown creation cannot safely inherit any bindings.
   return fmt.Errorf("unexpected new object identity")
  case origin==nil:
   return fmt.Errorf("missing prior object origin")
  case oldName!=name:
   origin.Renamed=true
   origin.Changes=append(origin.Changes,l)
  case st.Keyword(0)==kwAlter&&altered&&alter==name:
   origin.Changes=append(origin.Changes,l)
   if definesAlter{origin.LastAlter=&l}
   origin.alter(l,raw)
  }
  next[name]=origin
 }
 for name,id:=range h.ids{
  if _,ok:=after[name];!ok{h.Trace.Gone[name]=l}
  if st.Keyword(0)==kwDetach&&!seen[id]{h.archive[id]=before[name]}
 }
 for name:=range after{delete(h.Trace.Gone,name)}
 h.Trace.Origins=next
 h.ids=maps.Clone(after)
 return nil
}
