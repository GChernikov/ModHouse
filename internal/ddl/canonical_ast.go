package ddl

import (
 "reflect"

 "github.com/gchernikov/modhouse/internal/chast"
)

// Compare exact JSON structure, including numbers and setting values.
// Do not normalize flags, reorder children, or erase values in the AST.
// Unsupported ASTs return errors rather than declaring equality.
// The input stays inside the process; no server query or SQL logging.
func sameLocalAST(a,b string)(bool,error){
 var same bool
 err:=chast.WithParser(func(p chast.Parser)error{
  x,err:=p.Parse(a);if err!=nil{return err}
  y,err:=p.Parse(b);if err!=nil{return err}
  same=reflect.DeepEqual(x,y)
  return nil
 })
 return same,err
}
