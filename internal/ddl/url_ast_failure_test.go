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
