// Standalone runtime experiment. No dependency is added to ModHouse.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("usage: probe parser.wasm compiler|interpreter")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b, err := os.ReadFile(os.Args[1])
	if err != nil { return err }
	var cfg wazero.RuntimeConfig
	switch os.Args[2] {
	case "compiler": cfg = wazero.NewRuntimeConfigCompiler()
	case "interpreter": cfg = wazero.NewRuntimeConfigInterpreter()
	default: return fmt.Errorf("unknown runtime")
	}
	cfg = cfg.WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling | experimental.CoreFeaturesExtendedConst | experimental.CoreFeaturesTypedFunctionReferences).
		WithCloseOnContextDone(true).WithMemoryLimitPages(4096)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	defer rt.Close(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil { return err }
	start := time.Now()
	c, err := rt.CompileModule(ctx, b)
	if err != nil { return fmt.Errorf("compile: %w",err) }
	defer c.Close(ctx)
	fmt.Println("compile",time.Since(start))
	start = time.Now()
	m, err := rt.InstantiateModule(ctx,c,wazero.NewModuleConfig().WithStartFunctions("_initialize"))
	if err != nil { return fmt.Errorf("instantiate: %w",err) }
	defer m.Close(ctx)
	fmt.Println("instantiate",time.Since(start))
	call := func(name string,args ...uint64)([]uint64,error){
		f:=m.ExportedFunction(name)
		if f==nil{return nil,fmt.Errorf("missing export %s",name)}
		return f.Call(ctx,args...)
	}
	query := func(name,sql string,extra ...uint64)(bool,[]byte,error){
		b:=[]byte(sql)
		ptr,e:=call("ch_alloc",uint64(len(b)))
		if e!=nil{return false,nil,e}
		if len(ptr)!=1{return false,nil,fmt.Errorf("invalid allocation result")}
		defer call("ch_free",ptr[0])
		if !m.Memory().Write(uint32(ptr[0]),b){return false,nil,fmt.Errorf("write out of bounds")}
		args:=append([]uint64{ptr[0],uint64(len(b))},extra...)
		ok,e:=call(name,args...)
		if e!=nil{return false,nil,e}
		p,e:=call("ch_result_data")
		if e!=nil{return false,nil,e}
		n,e:=call("ch_result_size")
		if e!=nil{return false,nil,e}
		out,read:=m.Memory().Read(uint32(p[0]),uint32(n[0]))
		if !read{return false,nil,fmt.Errorf("read out of bounds")}
		return ok[0]!=0,append([]byte(nil),out...),nil
	}
	f,e:=call("ch_features")
	if e!=nil{return e}
	if f[0]&5!=5{return fmt.Errorf("formatter or AST unavailable")}
	// Check recovery from syntax errors and the exception path, not merely a happy-path parse.
	cases:=[]struct{sql string; ok bool}{
		{"SELECT 1",true},
		{"SELECT 1 +",false},
		{"SELECT sum(x) OVER (ROWS BETWEEN UNBOUNDED FOLLOWING AND CURRENT ROW) FROM t",false},
		{"SELECT 1 + 2",true},
		{"CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 300",true},
	}
	for _,tc:=range cases{
		ok,out,e:=query("ch_parse",tc.sql)
		if e!=nil{return fmt.Errorf("%s: %w",tc.sql,e)}
		if ok!=tc.ok{return fmt.Errorf("unexpected parse result %s: %s",tc.sql,out)}
		if !ok{continue}
		var doc struct{AST json.RawMessage `json:"ast"`}
		if e:=json.Unmarshal(out,&doc);e!=nil{return e}
		if len(doc.AST)==0||string(doc.AST)=="null"{return fmt.Errorf("missing AST")}
		ok,round,e:=query("ch_format_json",string(doc.AST),1)
		if e!=nil||!ok{return fmt.Errorf("format AST: %v %s",e,round)}
		ok,direct,e:=query("ch_format",tc.sql,1)
		if e!=nil||!ok||string(direct)!=string(round){return fmt.Errorf("roundtrip mismatch: %v",e)}
	}
	start=time.Now()
	for i:=0;i<100;i++{
		ok,_,e:=query("ch_parse",cases[4].sql)
		if e!=nil||!ok{return fmt.Errorf("repeat parse: %v",e)}
	}
	fmt.Println("100 parses",time.Since(start))
	fmt.Println("PASS",os.Args[2])
	return nil
}
