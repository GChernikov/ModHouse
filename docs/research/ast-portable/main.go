// Research-only portable DDL prototype. No production dependency.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// The CI downloads the validated exnref artifact before building.
//go:embed parser.wasm
var wasm []byte

type obj = map[string]any
type parser struct{ mod api.Module; ctx context.Context }

func (p parser) call(name string,args ...uint64)([]uint64,error){
	f:=p.mod.ExportedFunction(name)
	if f==nil{return nil,fmt.Errorf("missing WASM export %s",name)}
	return f.Call(p.ctx,args...)
}
func(p parser) invoke(name string,input []byte,extra ...uint64)([]byte,error){
	ptr,e:=p.call("ch_alloc",uint64(len(input)))
	if e!=nil{return nil,e}
	defer p.call("ch_free",ptr[0])
	if !p.mod.Memory().Write(uint32(ptr[0]),input){return nil,fmt.Errorf("out of bounds")}
	ok,e:=p.call(name,append([]uint64{ptr[0],uint64(len(input))},extra...)...)
	if e!=nil{return nil,e}
	d,e:=p.call("ch_result_data");if e!=nil{return nil,e}
	n,e:=p.call("ch_result_size");if e!=nil{return nil,e}
	b,read:=p.mod.Memory().Read(uint32(d[0]),uint32(n[0]))
	if !read{return nil,fmt.Errorf("out of bounds")}
	if ok[0]==0{return nil,fmt.Errorf("%s refused input",name)}
	return bytes.Clone(b),nil
}
func(p parser) parse(sql string)(obj,error){
	b,e:=p.invoke("ch_parse",[]byte(sql));if e!=nil{return nil,e}
	var doc obj
	d:=json.NewDecoder(bytes.NewReader(b));d.UseNumber()
	if e=d.Decode(&doc);e!=nil{return nil,e}
	a:=asObj(doc["ast"]);if a==nil{return nil,fmt.Errorf("AST unavailable")}
	return a,nil
}
func(p parser) render(a obj)(string,error){
	b,e:=json.Marshal(a);if e!=nil{return "",e}
	out,e:=p.invoke("ch_format_json",b,1);return string(out),e
}
func asObj(v any)obj{x,_:=v.(map[string]any);return x}
func str(v any)string{x,_:=v.(string);return x}
func list(v any)[]any{x,_:=v.([]any);return x}
func child(a obj,key string)obj{return asObj(a[key])}
func truth(a obj,key string)bool{return a[key]==true}
func children(a obj)[]any{return list(a["children"])}

type variable struct{
	Name string
	Address string
	Value string
	Required bool
}
type dependency struct{Kind,Name string}
type result struct{
	SQL string
	Variables []variable
	Dependencies []dependency
}
type slot struct{address,role string; field obj; required bool}
var safeName=regexp.MustCompile("[^A-Z0-9_]")
func name(s string)string{
	s=safeName.ReplaceAllString(strings.ToUpper(s),"_")
	if s==""||s[0]<'A'||s[0]>'Z'{s="V_"+s};return s
}
func stringField(n obj)obj{
	if str(n["type"])=="Literal"{n=child(n,"value")}
	if str(n["field_type"])!="String"{return nil};return n
}

// This deliberately narrow experiment supports ordinary table DDL and selected
// dictionary sources. Unsupported resources fail closed instead of claiming
// their SQL is safe for Git. It is not a general-purpose secret scanner.
func(p parser) portable(sql string)(result,error){
	var out result
	a,e:=p.parse(sql);if e!=nil{return out,e}
	if a["type"]!="CreateQuery"||truth(a,"attach")||truth(a,"replace_table")||truth(a,"is_ordinary_view")||truth(a,"is_materialized_view")||str(a["as_table"])!=""||a["select"]!=nil||a["as_table_function"]!=nil{return out,fmt.Errorf("unsupported create form")}
	object:=str(a["table"]);if object==""{return out,fmt.Errorf("missing object")}
	var slots []slot
	add:=func(address,role string,field obj,required bool)error{
		if field==nil{return fmt.Errorf("unsupported value at %s",address)}
		slots=append(slots,slot{address,role,field,required});return nil
	}
	dep:=func(kind,value string){out.Dependencies=append(out.Dependencies,dependency{kind,value})}
	if c:=str(a["cluster"]);c!=""{dep("cluster",c)}
	engine:=child(child(a,"storage"),"engine")
	en:=str(engine["name"])
	args:=children(child(engine,"arguments"))
	if truth(a,"is_dictionary"){
		source:=child(child(a,"dictionary"),"source")
		switch strings.ToUpper(str(source["name"])){
		case "CLICKHOUSE","MYSQL","POSTGRESQL","HTTP":
		default:return result{},fmt.Errorf("unclassified dictionary source")
		}
		for _,v:=range children(child(source,"elements")){
			pair:=asObj(v);key:=strings.ToLower(str(pair["first"]));n:=child(pair,"second");f:=stringField(n)
			switch key{
			case "host","url","password":
				if e=add("source."+key,"SOURCE_"+strings.ToUpper(key),f,key!="host");e!=nil{return result{},e}
			case "name":
				if f!=nil{dep("named_collection",str(f["value"]))}else if n["type"]=="Identifier"{dep("named_collection",str(n["name"]))}else{return result{},fmt.Errorf("unknown named collection")}
			case "user":
				if f!=nil&&strings.Contains(str(f["value"]),"[HIDDEN]"){if e=add("source.user","SOURCE_USER",f,true);e!=nil{return result{},e}}
			case "db","port","table","format","query":
				// Embedded query text is not analysed; report it as a review dependency.
				if key=="query"{dep("manual_review","dictionary query")}
			default:return result{},fmt.Errorf("unclassified dictionary source key %s",key)
			}
		}
	}else{
		switch en{
		case "Kafka":
			if len(args)>0{
				n:=asObj(args[0]);if n["type"]=="Identifier"{dep("named_collection",str(n["name"]))}else if e=add("engine.0","BROKER_LIST",stringField(n),false);e!=nil{return result{},e}
			}
		case "URL":
			if len(args)==0{return result{},fmt.Errorf("missing URL")}
			n:=asObj(args[0]);if n["type"]=="Identifier"{dep("named_collection",str(n["name"]))}else if e=add("engine.0","URL",stringField(n),true);e!=nil{return result{},e}
			// Additional arguments can contain HTTP headers or credentials.
			if len(args)>3{return result{},fmt.Errorf("unclassified URL arguments")}
		case "Distributed":
			if len(args)==0||stringField(asObj(args[0]))==nil{return result{},fmt.Errorf("unknown cluster")}
			dep("cluster",str(stringField(asObj(args[0]))["value"]))
		case "Memory","Null","MergeTree","ReplacingMergeTree":
		default:return result{},fmt.Errorf("unclassified engine")
		}
		for _,v:=range list(child(child(a,"storage"),"settings")["changes"]){
			c:=asObj(v);key:=str(c["name"]);f:=stringField(child(c,"value"))
			switch key{
			case "kafka_broker_list":
				if e=add("setting."+key,strings.ToUpper(key),f,false);e!=nil{return result{},e}
			case "kafka_sasl_password":
				if e=add("setting."+key,strings.ToUpper(key),f,true);e!=nil{return result{},e}
			case "storage_policy":
				if f==nil{return result{},fmt.Errorf("unknown storage policy")};if str(f["value"])!="default"{dep("storage_policy",str(f["value"]))}
			default:
				if f!=nil&&strings.Contains(str(f["value"]),"[HIDDEN]"){if e=add("setting."+key,strings.ToUpper(key),f,true);e!=nil{return result{},e}}
			}
		}
	}
	// Each marker replaces one typed AST field. Reparse verifies the entire
	// modified AST; exact marker multiplicity avoids a blind global value match.
	markers:=map[string]string{};used:=map[string]bool{};addresses:=map[string]bool{}
	for i,s:=range slots{
		if addresses[s.address]{return result{},fmt.Errorf("duplicate slot")};addresses[s.address]=true
		n:=name(object+"_"+s.role);base:=n
		for i:=2;used[n];i++{n=fmt.Sprintf("%s_%d",base,i)};used[n]=true
		value:=str(s.field["value"]);required:=s.required||strings.Contains(value,"[HIDDEN]")
		if required{value=""}
		out.Variables=append(out.Variables,variable{n,s.address,value,required})
		h:=sha256.Sum256([]byte(fmt.Sprintf("%s:%d",sql,i)))
		marker:=fmt.Sprintf("mh_portable_%x",h[:12])
		if strings.Contains(sql,marker){return result{},fmt.Errorf("marker collision")}
		s.field["value"]=marker
		markers[marker]="$"+"{"+n+"}"
	}
	rendered,e:=p.render(a);if e!=nil{return result{},e}
	check,e:=p.parse(rendered);if e!=nil||!reflect.DeepEqual(check,a){return result{},fmt.Errorf("modified AST not stable")}
	for m,v:=range markers{
		if strings.Count(rendered,m)!=1{return result{},fmt.Errorf("ambiguous or masked marker")}
		rendered=strings.Replace(rendered,m,v,1)
	}
	if strings.Contains(rendered,"[HIDDEN]"){return result{},fmt.Errorf("unhandled hidden value")}
	out.SQL=rendered
	return out,nil
}
func run()error{
	ctx,cancel:=context.WithTimeout(context.Background(),3*time.Minute);defer cancel()
	cfg:=wazero.NewRuntimeConfigCompiler().WithCoreFeatures(api.CoreFeaturesV2|experimental.CoreFeaturesExceptionHandling|experimental.CoreFeaturesExtendedConst|experimental.CoreFeaturesTypedFunctionReferences).WithCloseOnContextDone(true).WithMemoryLimitPages(4096)
	rt:=wazero.NewRuntimeWithConfig(ctx,cfg);defer rt.Close(ctx)
	if _,e:=wasi_snapshot_preview1.Instantiate(ctx,rt);e!=nil{return e}
	c,e:=rt.CompileModule(ctx,wasm);if e!=nil{return e};defer c.Close(ctx)
	m,e:=rt.InstantiateModule(ctx,c,wazero.NewModuleConfig().WithStartFunctions("_initialize"));if e!=nil{return e}
	p:=parser{m,ctx}
	type fixture struct{Name,SQL string;Want,Absent []string;Vars int;Refuse bool}
	b,e:=os.ReadFile(os.Args[1]);if e!=nil{return e}
	var fixtures []fixture;if e=json.Unmarshal(b,&fixtures);e!=nil{return e}
	failed:=0
	for _,f:=range fixtures{
		r,e:=p.portable(f.SQL)
		if f.Refuse&&e!=nil{fmt.Println("PASS refused",f.Name);continue}
		if e!=nil||f.Refuse{fmt.Println("FAIL",f.Name,e);failed++;continue}
		j,_:=json.Marshal(r);s:=string(j);ok:=len(r.Variables)==f.Vars
		for _,v:=range f.Want{ok=ok&&strings.Contains(s,v)}
		for _,v:=range f.Absent{ok=ok&&!strings.Contains(s,v)}
		if !ok{fmt.Println("FAIL",f.Name,s);failed++}else{fmt.Println("PASS",f.Name,s)}
	}
	if failed>0{return fmt.Errorf("%d failed",failed)};return nil
}
func main(){if len(os.Args)!=2{fmt.Fprintln(os.Stderr,"usage: ast-portable fixtures.json");os.Exit(2)};if e:=run();e!=nil{fmt.Fprintln(os.Stderr,e);os.Exit(1)}}
