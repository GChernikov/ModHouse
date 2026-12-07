// Experimental backend, only built with the astresearch tag.
//go:build astresearch

package chast
import (
 "bytes"
 "context"
 _ "embed"
 "encoding/json"
 "fmt"
 "os"
 "sync"
 "github.com/tetratelabs/wazero"
 "github.com/tetratelabs/wazero/api"
 "github.com/tetratelabs/wazero/experimental"
 "github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)
//go:embed parser.wasm
var wasm []byte

type obj = map[string]any
type Parser struct{ mod api.Module; ctx context.Context }

func (p Parser) call(name string,args ...uint64)([]uint64,error){
	f:=p.mod.ExportedFunction(name)
	if f==nil{return nil,fmt.Errorf("missing WASM export %s",name)}
	return f.Call(p.ctx,args...)
}
func(p Parser) invoke(name string,input []byte,extra ...uint64)([]byte,error){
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
	if ok[0]==0{if os.Getenv("MODHOUSE_AST_TEST_DIAGNOSTICS")=="1"{return nil,fmt.Errorf("%s: %s",name,b)};return nil,fmt.Errorf("%s refused input",name)}
	return bytes.Clone(b),nil
}
func(p Parser) Parse(sql string)(obj,error){
	b,e:=p.invoke("ch_parse",[]byte(sql));if e!=nil{return nil,e}
	var doc obj
	d:=json.NewDecoder(bytes.NewReader(b));d.UseNumber()
	if e=d.Decode(&doc);e!=nil{return nil,e}
	a:=asObj(doc["ast"]);if a==nil{if os.Getenv("MODHOUSE_AST_TEST_DIAGNOSTICS")=="1"{return nil,fmt.Errorf("AST unavailable: %v",doc["ast_error"])};return nil,fmt.Errorf("AST unavailable")}
	return a,nil
}
func(p Parser) Render(a obj)(string,error){
	b,e:=json.Marshal(a);if e!=nil{return "",e}
	out,e:=p.invoke("ch_format_json",b,1);return string(out),e
}
func asObj(v any)obj{x,_:=v.(map[string]any);return x}
func str(v any)string{x,_:=v.(string);return x}
func list(v any)[]any{x,_:=v.([]any);return x}
func child(a obj,key string)obj{return asObj(a[key])}
func truth(a obj,key string)bool{return a[key]==true}
func children(a obj)[]any{return list(a["children"])}


var mu sync.Mutex
var once sync.Once
var instance Parser
var initErr error
// Serialized access: WASM exposes a single shared result buffer.
func WithParser(f func(Parser)error)error{
 mu.Lock();defer mu.Unlock()
 once.Do(func(){
  ctx:=context.Background()
  cfg:=wazero.NewRuntimeConfigCompiler().WithCoreFeatures(api.CoreFeaturesV2|experimental.CoreFeaturesExceptionHandling|experimental.CoreFeaturesExtendedConst|experimental.CoreFeaturesTypedFunctionReferences).WithMemoryLimitPages(4096)
  rt:=wazero.NewRuntimeWithConfig(ctx,cfg)
  if _,initErr=wasi_snapshot_preview1.Instantiate(ctx,rt);initErr!=nil{return}
  var c wazero.CompiledModule
  c,initErr=rt.CompileModule(ctx,wasm);if initErr!=nil{return}
  var m api.Module
  m,initErr=rt.InstantiateModule(ctx,c,wazero.NewModuleConfig().WithStartFunctions("_initialize"));if initErr!=nil{return}
  instance=Parser{m,ctx}
 })
 if initErr!=nil{return initErr}
 return f(instance)
}
