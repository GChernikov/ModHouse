//go:build astresearch

package ddl

import (
 "fmt"
 "os"

 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// Checked is used only for portable dump. Do not silently omit a value if
// the parser or source mapping is incomplete. Legacy redaction stays active.
func PortableOfChecked(object,engine,ddl,dbVar string)(Portable,error){
 if os.Getenv("MODHOUSE_AST_CONSUMERS")!="1"{return PortableOf(object,engine,ddl,dbVar),nil}
 sts:=sqlfile.Statements(ddl)
 if len(sts)!=1{return Portable{},fmt.Errorf("portable AST requires one statement")}
 in,err:=sqlfile.InspectAST(sts[0],ddl)
 if err!=nil{return Portable{},fmt.Errorf("cannot inspect portable DDL: %w",err)}
 if in.NestedSource{return Portable{},fmt.Errorf("portable AST does not classify nested dictionary SOURCE")}
 return classifyPortable(object,in.Engine,ddl,dbVar,in.Places,in.Collection,in.Dictionary,in.Source),nil
}
