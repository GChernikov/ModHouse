// Research harness only. Pinned official ClickHouse WASM module; no database.
// Never run this against production SQL containing secrets.
import { readFile, writeFile } from 'node:fs/promises';
import { WASI } from 'node:wasi';
import assert from 'node:assert/strict';

const [wasm, corpus, output = 'ast-report.json'] = process.argv.slice(2);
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
const json = x => JSON.stringify(x);
const parse = s => {
  const r=invoke(s,x.ch_parse);
  return {ok:r.ok,...parseJSON(r.out)};
};
const formatSQL = s => invoke(s,x.ch_format,1);
const formatAST = a => invoke(json(a),x.ch_format_json,1);
const children = n => n?.children ?? [];
// Observed PR19 policy, deliberately not generalized to all engine arguments.
const engines={Distributed:[0],FileLog:[0],Kafka:[0,1,2],S3:[0,1,2],S3Queue:[0,1,2],URL:[0],HDFS:[0],MySQL:[0,3,4],PostgreSQL:[0,3,4]};
const sourceKeys=new Set(['host','port','user','password','db','url']);
function slots(a) {
  const out=[];
  const put=(address,value)=>out.push({address,value});
  const settings=n=>{for(const c of n?.changes??[])put('setting.'+c.name,c.value);};
  if(a.type==='CreateQuery'){
    if(a.cluster) put('on_cluster',a.cluster);
    if(a.storage){
      const s=a.storage, e=s.engine;
      const positions=/^Replicated.*MergeTree$/.test(e?.name??'')?[0,1]:(engines[e?.name]??[]);
      for(const i of positions)if(children(e?.arguments)[i])put('engine.'+i,children(e.arguments)[i]);
      if(s.ttl_table)put('ttl',s.ttl_table);
      settings(s.settings);
    }
    for(const p of children(a.dictionary?.source?.elements))
      if(sourceKeys.has(p.first))put('source.'+p.first,p.second);
  }
  if(a.type==='AlterQuery'){
    if(a.cluster) put('on_cluster',a.cluster);
    for(const c of children(a.command_list)){
      if(c.command_type==='MODIFY_SETTING')settings(c.settings_changes);
      if(c.command_type==='MODIFY_TTL')put('ttl',c.ttl);
    }
  }
  return out;
}
const table='CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id';
const cases=[
 ['control',table,[]],
 ['numeric',table+' SETTINGS parts_to_throw_insert = 300',['setting.parts_to_throw_insert']],
 ['uint64',table+' SETTINGS max_bytes_to_merge_at_max_space_in_pool = 18446744073709551615',['setting.max_bytes_to_merge_at_max_space_in_pool']],
 ['kafka',"CREATE TABLE k (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'mh:9092', kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow'",['setting.kafka_broker_list','setting.kafka_topic_list','setting.kafka_group_name','setting.kafka_format']],
 ['dictionary',"CREATE DICTIONARY d (id UInt64, v String) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'mh' PORT 9000 USER 'u' PASSWORD 'dummy' DB 'db' TABLE 't')) LAYOUT(HASHED()) LIFETIME(60)",['source.host','source.port','source.user','source.password','source.db']],
 ['ttl',table+' TTL d + INTERVAL 30 DAY',['ttl']],
 ['modify',"ALTER TABLE t ADD COLUMN v UInt8, MODIFY SETTING max_suspicious_broken_parts = 400, parts_to_throw_insert = 300",['setting.max_suspicious_broken_parts','setting.parts_to_throw_insert']],
 ['reset',"ALTER TABLE t RESET SETTING parts_to_throw_insert",[]],
 ['rename-column',"ALTER TABLE t RENAME COLUMN d TO d2",[]],
 ['rename',"RENAME TABLE t TO t2",[]],
 ['exchange',"EXCHANGE TABLES t AND t2",[]],
 ['copy',"CREATE TABLE t2 AS t",[]],
 ['detach',"DETACH TABLE t",[]],
 ['attach',"ATTACH TABLE t",[]],
 ['native-setting-param',table+' SETTINGS parts_to_throw_insert = {limit:UInt64}',null],
 ['native-set-param',"SET max_threads = {threads:UInt64}",null],
 ['custom-disk',table+" SETTINGS disk = disk(type = 'local', path = '/tmp/mh')",null],
 ['native-dict-param',"CREATE DICTIONARY d (id UInt64, v String) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST {host:String} PORT 9000 USER 'u' PASSWORD 'dummy' DB 'db' TABLE 't')) LAYOUT(HASHED()) LIFETIME(60)",null],
 ['native-identifier',"CREATE TABLE {tbl:Identifier} (id UInt64) ENGINE = Memory",null],
 ['modhouse-marker',table+' SETTINGS parts_to_throw_insert = 9137000000000001',['setting.parts_to_throw_insert']],
 ['mv-query-setting',"CREATE MATERIALIZED VIEW mv TO t AS SELECT id FROM src SETTINGS max_threads = 2",[]]
];
const input=cases.map(([name,sql,expected])=>({suite:'focused',path:name,index:0,sql,expected}));
if(corpus)for(const line of (await readFile(corpus,'utf8')).split('\n'))if(line.trim())input.push(JSON.parse(line));
const results=[];
for(const item of input){
  const {suite,path,index,sql,expected}=item;
  const row={suite,path,index,kind:sql.match(/^\s*([a-z]+)/i)?.[1]?.toUpperCase()??'other'};
  try{
    const p=parse(sql);
    if(!p.ok){row.status='parse-error';row.error=p.error?.message??'parse failed';}
    else if(!p.ast){row.status='no-ast';row.error=p.ast_error??'AST not available';}
    else{
      row.astType=p.ast.type;
      const round=formatAST(p.ast), direct=formatSQL(sql);
      if(!round.ok||!direct.ok){row.status='format-error';row.error=round.ok?direct.out:round.out;}
      else if(round.out!==direct.out){row.status='format-mismatch';row.direct=direct.out;row.round=round.out;}
      else{
        const p2=parse(round.out);
        row.status=p2.ok&&p2.ast&&json(p.ast)===json(p2.ast)?'ast-stable':'ast-changed';
        row.addresses=slots(p.ast).map(p=>p.address);
        if(expected)row.addressMatch=json([...row.addresses].sort())===json([...expected].sort());
      }
    }
  }catch(e){row.status='exception';row.error=String(e);}
  results.push(row);
}
const counts={};
for(const r of results){const c=counts[r.suite]??={};c[r.status]=(c[r.status]??0)+1;}
console.log(JSON.stringify(counts,null,2));
for(const r of results.filter(r=>r.suite==='focused'))console.log(r.path,r.status,r.addressMatch??'',r.error??'');
await writeFile(output,JSON.stringify({counts,results},null,2)+'\n');
// A focused failure should be visible in CI. Unsupported experimental native
// parameters are measurements; not yet part of the required ModHouse contract.
if(results.some(r=>r.suite==='focused'&&cases.find(c=>c[0]===r.path)?.[2]!==null&&(r.status!=='ast-stable'||r.addressMatch!==true)))process.exitCode=1;
