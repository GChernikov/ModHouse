package engine

import (
 "context"
 "database/sql"
 "fmt"
 "time"
 "log/slog"

 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// Execution observer is enabled only in the research refresh path, which
// already executes files sequentially. No production install change.
type executionObserver struct{
 scripts *[]sqlfile.Script
 tracker *sqlfile.ObservedHistory
 count int
 reads int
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
 l:=sqlfile.Located{Script:len(*o.scripts),Statement:stmts[index-1]}
 var ids map[string]string
 if !sqlfile.CanReuseIdentity(l.Statement){
  var err error
  ids,err=observedIDs(ctx,c)
  if err!=nil{return err}
  o.reads++
 }
 if err:=o.tracker.Observe(l,raw,ids);err!=nil{return fmt.Errorf("observer: %s at statement %d: %w",path,index,err)}
 return nil
}

func observedIDs(ctx context.Context,c *sql.Conn)(map[string]string,error){
 rows,err:=c.QueryContext(ctx,`SELECT name,toString(uuid) FROM system.tables WHERE database=currentDatabase() AND NOT is_temporary AND NOT startsWith(name,'.') ORDER BY name`)
 if err!=nil{return nil,fmt.Errorf("observer: catalog read failed")}
 defer rows.Close()
 ids:=map[string]string{}
 for rows.Next(){
  var name,id string
  if err:=rows.Scan(&name,&id);err!=nil{return nil,fmt.Errorf("observer: catalog row failed")}
  if DefaultStateTables().Has(name){continue}
  ids[name]=id
 }
 if rows.Err()!=nil{return nil,fmt.Errorf("observer: catalog iteration failed")}
 return ids,nil
}

func(o *executionObserver) finish(ctx context.Context,db *sql.DB,log *slog.Logger)error{
 c,err:=db.Conn(ctx)
 if err!=nil{return err};defer c.Close()
 ids,err:=observedIDs(ctx,c);if err!=nil{return err}
 o.reads++
 log.InfoContext(ctx,"execution provenance","statements",o.count,"catalog_reads",o.reads,"observer_duration",o.elapsed)
 return o.tracker.VerifyIdentity(ids)
}
