// Experimental AST Bind, not a production implementation.
// All values are synthetic. No history inference or server execution here.
import assert from 'node:assert/strict';
import {writeFile,readFile} from 'node:fs/promises';
import {parse,formatSQL,formatAST,json,slots} from './ast-runtime.mjs';

const [wasm,corpus,output='bind-report.json']=process.argv.slice(2);
function ast(sql){
  const r=parse(sql);
  if(!r.ok||!r.ast)throw Error(r.error?.message??r.ast_error??'missing AST');
  return r.ast;
}
function render(a){
  const r=formatAST(a);
  if(!r.ok)throw Error(r.out);
  return r.out;
}
function unique(a,address){
  const matches=slots(a).filter(s=>s.address===address);
  if(matches.length!==1)throw Error('ambiguous or absent address '+address+' count='+matches.length);
  const v=matches[0].value;
  if(!v||typeof v!=='object')throw Error('unsupported slot '+address);
  if(address!=='ttl' && !(v.type==='Literal'||v.field_type && ['String','UInt64','Int64','Float64','Bool'].includes(v.field_type)))throw Error('nonliteral slot '+address);
  return v;
}
function replace(a,b){
  for(const k of Object.keys(a))delete a[k];
  Object.assign(a,b);
}
function bind(target,donor,bindings){
  const a=ast(target), d=ast(donor);
  for(const address of bindings)replace(unique(a,address),unique(d,address));
  const sql=render(a);
  assert.equal(json(ast(sql)),json(a),'mutated AST changes on reparse');
  return sql;
}
function restore(sql,markers){
  for(const [marker,template] of markers){
    const n=sql.split(marker).length-1;
    assert.equal(n,1,'missing, masked or ambiguous marker '+marker);
    sql=sql.replace(marker,()=>template);
  }
  return sql;
}
const table='CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id';
const kafka="CREATE TABLE k (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:1', kafka_topic_list = 'events', kafka_group_name = 'events', kafka_format = 'JSONEachRow'";
const dict="CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'local' PORT 9000 USER 'u' PASSWORD 'dummy' DB 'db' TABLE 't')) LAYOUT(HASHED()) LIFETIME(60)";
const cases=[
 {name:'same concrete value, distinct bindings',target:table+' SETTINGS parts_to_throw_insert = 300, parts_to_delay_insert = 300',donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101, parts_to_delay_insert = 9137000000000102',addresses:['setting.parts_to_throw_insert','setting.parts_to_delay_insert'],markers:[['9137000000000101','${LIMIT_A}'],['9137000000000102','${LIMIT_B}']],want:['parts_to_throw_insert = ${LIMIT_A}','parts_to_delay_insert = ${LIMIT_B}']},
 {name:'same value, one selected slot',target:table+' SETTINGS parts_to_throw_insert = 300, parts_to_delay_insert = 300',donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101',addresses:['setting.parts_to_throw_insert'],markers:[['9137000000000101','${LIMIT_A}']],want:['parts_to_throw_insert = ${LIMIT_A}','parts_to_delay_insert = 300']},
 {name:'kafka composite string',target:kafka,donor:kafka.replace("kafka_topic_list = 'events'","kafka_topic_list = 'mh_bind_01'"),addresses:['setting.kafka_topic_list'],markers:[["'mh_bind_01'","'${PREFIX}events'"]],want:["kafka_topic_list = '${PREFIX}events'","kafka_group_name = 'events'"]},
 {name:'dictionary host and password',target:dict,donor:dict.replace("HOST 'local'","HOST 'mh_bind_host'").replace("PASSWORD 'dummy'","PASSWORD 'mh_bind_pw'"),addresses:['source.host','source.password'],markers:[["'mh_bind_host'","'${HOST}'"],["'mh_bind_pw'","'${PASSWORD}'"]],want:["HOST '${HOST}'","PASSWORD '${PASSWORD}'"]},
 {name:'engine argument',target:"CREATE TABLE t (id UInt64) ENGINE = Distributed('local', db, src)",donor:"CREATE TABLE t (id UInt64) ENGINE = Distributed('mh_bind_cluster', db, src)",addresses:['engine.0'],markers:[["'mh_bind_cluster'","'${CLUSTER}'"]],want:["'${CLUSTER}'"]},
 {name:'ttl whole expression',target:table+' TTL d + INTERVAL 30 DAY',donor:table+' TTL d + INTERVAL 9137000000000103 DAY',addresses:['ttl'],markers:[['9137000000000103','${DAYS}']],want:['${DAYS}']},
 {name:'uint64 precision unchanged',target:table+' SETTINGS max_bytes_to_merge_at_max_space_in_pool = 18446744073709551615, parts_to_throw_insert = 300',donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101',addresses:['setting.parts_to_throw_insert'],markers:[['9137000000000101','${LIMIT}']],want:['18446744073709551615','${LIMIT}']},
 {name:'reject missing address',target:table,donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101',addresses:['setting.parts_to_throw_insert'],refuse:true},
 {name:'reject duplicate address',target:table+' SETTINGS parts_to_throw_insert = 300, parts_to_throw_insert = 400',donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101',addresses:['setting.parts_to_throw_insert'],refuse:true},
 {name:'reject expression engine argument',target:"CREATE TABLE t (id UInt64) ENGINE = Distributed(concat('a','b'), db, src)",donor:"CREATE TABLE t (id UInt64) ENGINE = Distributed('mh_bind_cluster', db, src)",addresses:['engine.0'],refuse:true},
 {name:'reject marker collision',target:table+' SETTINGS parts_to_throw_insert = 300, parts_to_delay_insert = 9137000000000101',donor:table+' SETTINGS parts_to_throw_insert = 9137000000000101',addresses:['setting.parts_to_throw_insert'],markers:[['9137000000000101','${LIMIT}']],refuse:true},
];
const results=[];
for(const c of cases){
  let row={name:c.name};
  try{
    const marked=bind(c.target,c.donor,c.addresses);
    const sql=restore(marked,c.markers??[]);
    if(c.refuse)throw Error('unexpected success on refusal case');
    for(const s of c.want)assert.ok(sql.toLowerCase().includes(s.toLowerCase()),'missing '+s);
    row={...row,status:'pass',sql,marked};
  }catch(e){row={...row,status:c.refuse&&!String(e).includes('unexpected success')?'refused':'fail',error:String(e)};}
  results.push(row);console.log(JSON.stringify(row));
}
// Separately diagnose mismatches, including AST shape and address differences.
// This does not treat PR19 as an independent semantic oracle.
function diffs(a,b,path='',out=[]){
  if(out.length>=12||json(a)===json(b))return out;
  if(a&&b&&typeof a==='object'&&typeof b==='object'&&!JSON.isRawJSON(a)&&!JSON.isRawJSON(b)){
    for(const k of new Set([...Object.keys(a),...Object.keys(b)]))diffs(a[k],b[k],path+'/'+k,out);
  }else out.push({path,from:a,to:b});
  return out;
}
const diagnostics=[];
if(corpus)for(const line of (await readFile(corpus,'utf8')).split('\n')){
  if(!line.trim())continue;
  const item=JSON.parse(line);
  const r={suite:item.suite,path:item.path,index:item.index};
  try{
    const a=ast(item.sql), direct=formatSQL(item.sql), round=formatAST(a);
    const actual=slots(a).map(s=>s.address).sort(),expected=[...item.expected].sort();
    if(json(actual)!==json(expected)){r.expected=expected;r.actual=actual;}
    if(!direct.ok||!round.ok)r.error=direct.ok?round.out:direct.out;
    else if(direct.out!==round.out){r.direct=direct.out;r.round=round.out;r.diff=diffs(ast(direct.out),ast(round.out));}
    else {const d=diffs(a,ast(round.out));if(d.length)r.diff=d;}
  }catch(e){r.error=String(e);}
  if(r.error||r.diff||r.actual)diagnostics.push(r);
}
console.log('diagnostics',diagnostics.length,'address mismatches',diagnostics.filter(r=>r.actual).length);
for(const r of diagnostics.slice(0,12))console.log(JSON.stringify(r).slice(0,1800));
await writeFile(output,JSON.stringify({results,diagnostics},null,2)+'\n');
if(results.some(r=>r.status==='fail'))process.exitCode=1;
