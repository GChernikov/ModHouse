package sqlfile

import (
 "fmt"
 "maps"
 "slices"
 "github.com/gchernikov/modhouse/internal/envsub"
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
 if after==nil { after=h.ids }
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
   // Other kinds (e.g. LIVE VIEW on 25.5) are deliberately not represented
   // in lexical History. Track their server identity, but do not invent a
   // modeled Origin. The normal graph/dump/proof path handles their DDL.
   // Reject variables here rather than infer their provenance.
   c,ok:=ParseCreateOf(st,name)
   if !created&&ok&&c.Kind==Other&&c.Name==name&&len(st.Tokens)>0&&len(envsub.Scan(raw[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End]))==0{
    continue
   }
   return fmt.Errorf("unexpected new object identity")
  case origin==nil:
   // An already observed Other object has no modeled Origin. An unchanged
   // identity/name is not a new creation. Don't infer a binding or accept a
   // change to it based on a snapshot alone.
   if oldName==name&&(!altered||alter!=name){continue}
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
 // Preserve explicit DROP IF EXISTS intent even if the object never existed.
 if st.Keyword(0)==kwDrop { if d,ok:=ParseDrop(st);ok{for _,n:=range d.Names{if _,exists:=after[n.Name];!exists{h.Trace.Gone[n.Name]=l}}} }
 for name:=range after{delete(h.Trace.Gone,name)}
 h.Trace.Origins=next
 h.ids=maps.Clone(after)
 return nil
}

// CanReuseIdentity is limited to known statements which do not create, drop,
// rename or exchange catalog objects. Explicit ALTER writers still run.
func CanReuseIdentity(st Statement)bool{
 switch st.Keyword(0){
 case "SELECT","INSERT":return true
 case kwAlter:_,_,ok:=alterOf(st);return ok
 }
 return false
}

// VerifyIdentity guards the final snapshot against missed lifecycle effects.
func(h *ObservedHistory) VerifyIdentity(ids map[string]string)error{
 var added,removed,changed []string
 for name,id:=range ids{
  if old,ok:=h.ids[name];!ok{added=append(added,name)}else if old!=id{changed=append(changed,name)}
 }
 for name:=range h.ids{if _,ok:=ids[name];!ok{removed=append(removed,name)}}
 if len(added)+len(removed)+len(changed)>0{
  slices.Sort(added);slices.Sort(removed);slices.Sort(changed)
  return fmt.Errorf("final object identity differs: added=%v removed=%v changed_uuid=%v",added,removed,changed)
 }
 return nil
}
