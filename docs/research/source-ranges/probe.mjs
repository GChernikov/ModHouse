// Research check: source ranges must slice exact input bytes, not formatted SQL.
import { readFile } from 'node:fs/promises';
import { WASI } from 'node:wasi';
import assert from 'node:assert/strict';
const wasi=new WASI({version:'preview1',args:[],env:{},returnOnExit:true});
const {instance}=await WebAssembly.instantiate(await readFile(process.argv[2]),wasi.getImportObject());
wasi.initialize(instance);
const x=instance.exports, enc=new TextEncoder(), dec=new TextDecoder();
function parse(sql){
 const b=enc.encode(sql),p=x.ch_alloc(b.length);
 try{
  new Uint8Array(x.memory.buffer,p,b.length).set(b);
  const ok=x.ch_parse(p,b.length);
  const doc=JSON.parse(dec.decode(new Uint8Array(x.memory.buffer,x.ch_result_data(),x.ch_result_size()).slice()));
  assert.ok(ok,JSON.stringify(doc.error));assert.ok(doc.ast,doc.ast_error);
  assert.ok(Array.isArray(doc.source_ranges));
  return doc.source_ranges.map(r=>({address:r.address,command:r.command,text:dec.decode(b.slice(r.begin,r.end))}));
 }finally{x.ch_free(p)}
}
const base='CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id';
const cases=[
 [base+' SETTINGS a = 001, b = \'x\', c = true', [['setting.a',-1,'001'],['setting.b',-1,"'x'"],['setting.c',-1,'true']]],
 ['/* пример */ '+base+' TTL d + INTERVAL /* keep */ 30 DAY SETTINGS a = 123', [['ttl',-1,'d + INTERVAL /* keep */ 30 DAY'],['setting.a',-1,'123']]],
 ["ALTER TABLE t ON CLUSTER 'c' MODIFY SETTING a = 1, b = 2", [['setting.a',0,'1'],['setting.b',0,'2']]],
 ['ALTER TABLE t ADD COLUMN v UInt8, MODIFY TTL d + INTERVAL 7 DAY', [['ttl',1,'d + INTERVAL 7 DAY']]],
 [base+' SETTINGS a = 1, a = 2', [['setting.a',-1,'1'],['setting.a',-1,'2']]],
 [base+' TTL d + INTERVAL 30 DAY, d + INTERVAL 7 DAY TO DISK \'cold\'', [['ttl',-1,"d + INTERVAL 30 DAY, d + INTERVAL 7 DAY TO DISK 'cold'"]]],
];
let failed=0;
for(const [sql,expected] of cases){
 try{
  const got=parse(sql).map(r=>[r.address,r.command,r.text]).sort((a,b)=>JSON.stringify(a).localeCompare(JSON.stringify(b)));
  assert.deepEqual(got,expected.sort((a,b)=>JSON.stringify(a).localeCompare(JSON.stringify(b))));
  console.log('PASS',sql,JSON.stringify(got));
 }catch(e){failed++;console.log('FAIL',sql,String(e));}
}
if(failed)process.exitCode=1;
