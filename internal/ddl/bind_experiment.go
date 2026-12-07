//go:build astresearch

package ddl

import "os"

func Bind(target string, bound map[string]string, mask bool)(string,error){
 if os.Getenv("MODHOUSE_AST_SPANS")=="1" {return spanBind(target,bound,mask)}
 if os.Getenv("MODHOUSE_AST_BIND")=="render" {return spanBind(target,bound,mask)}
 return bindLegacy(target,bound,mask)
}
