package engine

import (
 "context"
 "database/sql"
 "fmt"
 "reflect"
 "time"

 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// Execution observer is enabled only in the research refresh path, which
// already executes files sequentially. No production install change.
type executionObserver struct{
 scripts *[]sqlfile.Script
 tracker *sqlfile.ObservedHistory
 count int
 elapsed time.Duration
}

func newExecutionObserver(scripts *[]sqlfile.Script)*executionObserver{
 return &executionObserver{scripts:scripts,tracker:sqlfile.NewObservedHistory()}
}

func (o *executionObserver) after(ctx context.Context,c *sql.Conn,path string,index int,raw string,section sqlfile.Section)error{
 start:=time.Now()
 defer func(){o.count++;o.elapsed+=time.Since(start)}()
 var stmts []sqlfile.Statement
 for _,s:=range sqlfile.Statements(raw){if s.Section==section{stmts=append(stmts,s)}}
 if index<1||index>len(stmts){return fmt.Errorf("observer: source index mismatch")}
 rows,err:=c.QueryContext(ctx,`SELECT name,toString(uuid) FROM system.tables WHERE database=currentDatabase() AND NOT is_temporary AND NOT startsWith(name,'.') ORDER BY name`)
 if err!=nil{return fmt.Errorf("observer: catalog read failed")}
 defer rows.Close()
 ids:=map[string]string{}
 for rows.Next(){
  var name,id string
  if err:=rows.Scan(&name,&id);err!=nil{return fmt.Errorf("observer: catalog row failed")}
  if DefaultStateTables().Has(name){continue}
  ids[name]=id
 }
 if rows.Err()!=nil{return fmt.Errorf("observer: catalog iteration failed")}
 l:=sqlfile.Located{Script:len(*o.scripts),Statement:stmts[index-1]}
 if err:=o.tracker.Observe(l,raw,ids);err!=nil{return fmt.Errorf("observer: %s at statement %d: %w",path,index,err)}
 return nil
}

func(o *executionObserver) compare(want *sqlfile.Trace)error{
 got:=o.tracker.Trace
 // Raw SQL and metadata values are never printed. This is a strict A/B check,
 // not a fallback: a difference means the experiment has not yet established
 // equivalence and publication must stop.
 for name,v:=range want.Origins{
  if !reflect.DeepEqual(got.Origins[name],v){return fmt.Errorf("observed origin differs for object %q",name)}
 }
 for name:=range got.Origins{
  if want.Origins[name]==nil{return fmt.Errorf("observed unexpected origin for object %q",name)}
 }
 if !reflect.DeepEqual(got.Gone,want.Gone){return fmt.Errorf("observed gone map differs")}
 return nil
}
