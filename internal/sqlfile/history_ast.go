package sqlfile

import (
 "fmt"

 "github.com/gchernikov/modhouse/internal/chast"
)

// History uses only the checked source-range adapter. No render or legacy
// Places retry; lifecycle handling remains in the existing state machine.
func astHistoryWrites(o *Origin,l Located,raw string,create bool)error{
 return chast.WithParser(func(p chast.Parser)error{
  a,places,err:=inspectStatement(p,l.Statement,raw)
  if err!=nil{return err}
  if create&&a["type"]!="CreateQuery"||!create&&a["type"]!="AlterQuery"{return fmt.Errorf("unexpected history AST")}
  if o.Places==nil{o.Places=map[string]Written{}}
  write:=func(command int)error{
   for _,r:=range places{
    if r.Command!=command{continue}
    o.Places[r.Address]=Written{Text:raw[r.Off:r.End],At:l}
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
