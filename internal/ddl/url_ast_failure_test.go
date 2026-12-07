package ddl

import (
 "strings"
 "testing"
)

func TestURLInspectionFailsClosed(t *testing.T){
 const secret="synthetic-secret-never-log"
 bad:="CREATE TABLE t (x UInt8) ENGINE=URL('https://example.invalid/?token="+secret+"',"
 text,markers,err:=hideURLs(bad)
 if err==nil||text!=""||markers!=nil||strings.Contains(err.Error(),secret){t.Fatal("unverified SQL was not refused")}
 if strings.Contains(ShowURLs(bad),secret){t.Fatal("unverified SQL exposed a secret")}
}

func TestLiteralFreeLegacyDDL(t *testing.T){
 const safe="CREATE LIVE VIEW lv AS SELECT count() FROM t"
 text,markers,err:=hideURLs(safe)
 if err!=nil||text!=safe||len(markers)!=0{t.Fatal("literal-free legacy SQL refused",err)}
 for _,bad:=range []string{
  "CREATE LIVE VIEW lv AS SELECT 'https://example.invalid/?token=synthetic-secret'",
  "CREATE LIVE VIEW lv AS SELECT $$https://example.invalid/?token=synthetic-secret$$",
 }{
  text,_,err:=hideURLs(bad)
  if err==nil||text!=""||strings.Contains(ShowURLs(bad),"synthetic-secret"){t.Fatal("unsupported statement with potential secret was not refused")}
 }
}
