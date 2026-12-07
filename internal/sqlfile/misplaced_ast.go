//go:build astresearch

package sqlfile

import (
 "fmt"
 "os"

 "github.com/gchernikov/modhouse/internal/envsub"
)

// Scope selection remains the established lexical lifecycle/command policy.
// If a relevant placeholder cannot be checked by the parser, report failure
// instead of allowing it through. Never send the original SQL to a remote parser.
func MisplacedChecked(st Statement,raw string,isVar func(envsub.Placeholder)bool)([]Misplacement,error){
 if os.Getenv("MODHOUSE_AST_CONSUMERS")!="1"{return Misplaced(st,isVar),nil}
 pending:=misplacedAt(st,isVar,nil)
 if len(pending)==0{return nil,nil}
 in,err:=InspectAST(st,raw)
 if err!=nil{return pending,fmt.Errorf("cannot verify placeholder placement with ClickHouse AST")}
 places:=in.Places
 // Cluster offsets are not yet part of the upstream experimental sidecar.
 if i:=onClusterAt(st);i>=0{t:=st.Tokens[i];places=append(places,Place{Address:"on_cluster",Off:t.Off,End:t.End})}
 // Bare REPLACE/ATTACH deliberately have no parameterized model places.
 if st.Keyword(0)==kwReplace||st.Keyword(0)==kwAttach{
  var cluster []Place
  for _,p:=range places{if p.Address=="on_cluster"{cluster=append(cluster,p)}}
  places=cluster
 }
 return misplacedAt(st,isVar,places),nil
}
