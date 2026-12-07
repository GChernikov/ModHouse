// Research-only WASM ABI and preliminary AST slot traversal.
import { readFile } from 'node:fs/promises';
import { WASI } from 'node:wasi';
import assert from 'node:assert/strict';

const wasm = process.argv[2];
if (!wasm) throw Error('usage: node probe.mjs parser.wasm [corpus.jsonl] [report.json]');
if (!JSON.rawJSON) throw Error('Node with JSON.rawJSON required (preserve UInt64 exactly)');
const wasi = new WASI({version:'preview1',args:[],env:{},returnOnExit:true});
const {instance} = await WebAssembly.instantiate(await readFile(wasm),wasi.getImportObject());
wasi.initialize(instance);
const x = instance.exports;
assert.equal(x.ch_features() & 5,5,'formatter and AST JSON features required');
const enc = new TextEncoder(), dec = new TextDecoder();
function invoke(input, fn, ...args) {
  const b=enc.encode(input), p=x.ch_alloc(b.length);
  try {
    new Uint8Array(x.memory.buffer,p,b.length).set(b);
    const ok=!!fn(p,b.length,...args);
    const out=dec.decode(new Uint8Array(x.memory.buffer,x.ch_result_data(),x.ch_result_size()).slice());
    return {ok,out};
  } finally { x.ch_free(p); }
}
// Preserve all numeric lexemes to avoid corrupting large integers or decimal literals.
const parseJSON = s => JSON.parse(s,(k,v,c)=>typeof v==='number' ? JSON.rawJSON(c.source) : v);
export const json = x => JSON.stringify(x);
export const parse = s => {
  const r=invoke(s,x.ch_parse);
  return {ok:r.ok,...parseJSON(r.out)};
};
export const formatSQL = s => invoke(s,x.ch_format,1);
export const formatAST = a => invoke(json(a),x.ch_format_json,1);
export const children = n => n?.children ?? [];
// Observed PR19 policy, deliberately not generalized to all engine arguments.
const engines={Distributed:[0],FileLog:[0],Kafka:[0,1,2],S3:[0,1,2],S3Queue:[0,1,2],URL:[0],HDFS:[0],MySQL:[0,3,4],PostgreSQL:[0,3,4]};
const sourceKeys=new Set(['host','port','user','password','db','url']);
export function slots(a) {
  const out=[];
  const put=(address,value)=>out.push({address,value});
  const field=v=>v && ['String','UInt64','Int64','Float64','Bool','NumberLiteral'].includes(v.field_type);
  const literal=v=>v?.type==='Literal' && field(v.value);
  const settings=n=>{for(const c of n?.changes??[])if(!c.shorthand&&field(c.value))put('setting.'+c.name,c.value);};
  // ON CLUSTER belongs to the statement, not necessarily a CREATE or ALTER.
  if(a.cluster)put('on_cluster',a.cluster);
  if(a.type==='CreateQuery'&&!a.attach&&!a.replace_table&&!a.is_ordinary_view&&!a.is_materialized_view&&!a.refresh_strategy){
    // CREATE AS other precedes the engine in the author SQL, unlike an ordinary CREATE AS SELECT.
    if(a.storage&&!a.as_table){
      const s=a.storage,e=s.engine;
      const positions=/^Replicated.*MergeTree$/.test(e?.name??'')?[0,1]:(engines[e?.name]??[]);
      for(const i of positions){const v=children(e?.arguments)[i];if(literal(v))put('engine.'+i,v);}
      if(s.ttl_table)put('ttl',s.ttl_table);
      settings(s.settings);
    }
    for(const p of children(a.dictionary?.source?.elements))
      if(sourceKeys.has(p.first)&&literal(p.second))put('source.'+p.first,p.second);
  }
  if(a.type==='AlterQuery'){
    for(const c of children(a.command_list)){
      if(c.command_type==='MODIFY_SETTING')settings(c.settings_changes);
      if(c.command_type==='MODIFY_TTL')put('ttl',c.ttl);
    }
  }
  return out;
}
