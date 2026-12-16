const assert = require('node:assert/strict');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const p = require('/opt/upkeep/preflight.js');
const q = require('/opt/upkeep/queue.js');

const root=fs.mkdtempSync('/tmp/preflight-');
const dbpath='/tmp/preflight.db';
const git=(...args)=>execFileSync('git',args,{cwd:root,env:{PATH:process.env.PATH,HOME:root}}).toString().trim();
git('init','-q','-b','main');
const file='svc/go.mod';
const mod='module example.org/service\n\ngo 1.27.4\n';
const update=mod.replace('1.27.4','1.27.5');
fs.mkdirSync(root+'/svc');
fs.writeFileSync(root+'/'+file,mod);
fs.writeFileSync(root+'/svc/main.go','package service\n');
function snapshot() {
  git('add','.');
  return p.checkout(root,git('write-tree'));
}
let source=snapshot(), db=q.store(dbpath);
const check=(contents,notify=()=>{},src=source)=>p.check(db,src,[{path:file,contents}],notify);
assert(check(update));
assert(!check(mod));
const unused=mod+'\nrequire example.org/unused/v2 v2.0.0 // indirect\n';
const events=[];
assert(!check(unused,(_,status)=>events.push(status)));
assert.deepEqual(events,['waiting']);
db.close();
db=q.store(dbpath);
assert(!check(unused,assert.fail,{tree:source.tree,read:assert.fail}));
assert(!check(mod+'\nreplace example.org/local => /run/upkeep\n',(_,status)=>events.push(status)));
assert.deepEqual(events,['waiting','retry']);
assert.equal(db.prepare('SELECT count(*) n FROM untidy_modules').get().n,1);
assert(check(update));
const head='f'.repeat(40),parent='c'.repeat(40);
const commit={sha:head,parents:[{sha:parent}],files:[{filename:file,sha:p.blob(update)}]};
async function test(){
  const request=async url=>{
    assert.equal(url,'/git/trees/'+parent+'?recursive=1');
    return {tree:source.tree,truncated:false};
  };
  await assert.rejects(p.failed(db,async()=>({truncated:true,tree:[]}), '',commit,parent));
  assert(await p.failed(db,request,'',commit,parent));
  db.close();
  db=q.store(dbpath);
  assert(!check(update,assert.fail,{tree:source.tree,read:assert.fail}));
  assert(!p.check(db,source,[{path:file,contents:mod},{path:file,contents:update}],assert.fail));
  assert(check(update.replace('service','other')));
  fs.writeFileSync(root+'/svc/README.md','documentation only');
  source=snapshot();
  assert(!check(update));
  assert(!check(unused,assert.fail,{tree:source.tree,read:assert.fail}));
  fs.writeFileSync(root+'/svc/main.go','package service\nimport _ "fmt"\n');
  source=snapshot();
  assert(check(update));
  assert(!check(unused,(_,status)=>events.push(status)));
  assert.deepEqual(events,['waiting','retry','waiting']);
  // A change elsewhere in a mixed batch must not bypass module tidy.
  assert(!p.check(db,source,[{path:'app/package.json',contents:'{}'}, {path:file,contents:unused}],assert.fail));
  assert.equal(fs.readFileSync(root+'/'+file,'utf8'),mod);
  db.close();
  console.log('Verified isolated Go tidy, durable holds, transient failures and relevant input changes');
}
test().catch(err=>{console.error(err);process.exitCode=1;});
