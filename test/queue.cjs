const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const q = require(process.env.QUEUE_MODULE || '/opt/upkeep/queue.js');
const repo='example/project', bot='example[bot]', base='main';
const head='a'.repeat(40),parent='b'.repeat(40),revision='c'.repeat(40);
const identity={full_name:repo,node_id:'repo-id'};
const pr={state:'open',number:1,commits:1,changed_files:1,labels:[],user:{login:bot},
  base:{ref:base,repo:identity},head:{ref:'mp/upkeep/lib',sha:head,repo:identity}};
const digest=s=>createHash('sha256').update(s).digest('hex');
const original=JSON.stringify({devDependencies:{lib:'^1.0.0'}});
const proposed=JSON.stringify({devDependencies:{lib:'^2.0.0'}});
const lock='{"packages":{}}';
const changes={file:'web/package.json',before:original,after:proposed,current:original};
const evidence={package:'lib',file:changes.file,requested:'^2.0.0',manifest:digest(original),lockfile:digest(lock)};
assert(q.waiting(changes,[evidence],lock));
assert(!q.waiting(changes,[evidence],lock+' '));
assert(!q.waiting(changes,[{...evidence,requested:'^3.0.0'}],lock));
assert(!q.waiting({...changes,current:proposed},[evidence],lock));
const deps=(x,y)=>JSON.stringify({packages:{'node_modules/x':{version:x},'node_modules/y':{version:y}}});
assert(q.containsLock(deps(1,1),deps(2,1),deps(2,2)));
assert(!q.containsLock(deps(1,1),deps(2,2),deps(2,1)));
const mod={file:'go.mod',before:'a v1.0.0\nb v1.0.0',after:'a v1.1.0\nb v1.1.0',current:'a v1.1.0\nb v1.1.0\nc v1.0.0'};
const sum={file:'go.sum',before:'a v1.0.0 h1:one',after:'a v1.1.0 h1:two',current:'a v1.1.0 h1:two'};
assert(q.goIncluded([mod,sum]));
assert(!q.goIncluded([mod,{...sum,current:sum.before}]));
assert(!q.goIncluded([{...mod,current:'a v1.1.0'}]));
for (const edit of [{draft:true},{commits:2},{labels:['hold']},{assignees:[{}]},{user:{login:'human'}},{head:{...pr.head,ref:'fix'}}]) {
  assert(!q.eligible({...pr,...edit},repo,bot,base));
}

async function scenario(mode) {
  const db=q.store(':memory:'), writes=[],statuses=[];
  const defer=mode==='defer';
  const yaml=mode==='mapped'||mode==='unmapped';
  const refresh=yaml||mode==='refresh'||mode==='docs'||mode==='green';
  const filename=yaml?'k8s/lifecycle.yaml':defer?changes.file:'go.mod';
  if(defer) {
    db.exec("CREATE TABLE decisions AS SELECT 1 id,'waiting' status,'fp' fingerprint,unixepoch() checked");
    db.exec("CREATE TABLE blocked_inputs(id,package,file,requested,manifest,lockfile,fingerprint)");
    db.prepare("INSERT INTO blocked_inputs VALUES(1,?,?,?,?,?,'fp')").run(...Object.values(evidence));
  }
  if(mode==='green') db.prepare('INSERT INTO failed_proposals VALUES(?,?,?)').run(head,'inputs','proposal');
  let reads=0;
  async function request(url,method='GET',body) {
    if(method==='PATCH') {
      writes.push(body);
      return {...pr,state:'closed',merged:mode==='merged'};
    }
    if(method==='POST') {
      assert.equal(url,'/graphql');
      const [ref]=body.variables.input.refUpdates;
      assert.deepEqual(ref,{name:'refs/heads/mp/upkeep/lib',beforeOid:head,afterOid:'0'.repeat(40)});
      writes.push('delete');
      return {data:{updateRefs:{clientMutationId:null}}};
    }
    if(url.includes('/git/ref/')) return {object:{sha:revision}};
    if(url.includes('/pulls?')) return [pr];
    if(url.endsWith('/pulls/1')) {
      if (++reads>1 && mode==='race') return {...pr,head:{...pr.head,sha:parent}};
      return {...pr,mergeable:!refresh};
    }
    if(url.includes('/check-runs')) return {total_count:1,check_runs:[{head_sha:head,app:{id:15368},status:'completed',name:'upgrade-gate',conclusion:yaml||mode==='green'?'success':'failure'}]};
    if(url.endsWith('/commits/'+head)) return {sha:head,commit:{verification:{verified:mode!=='unsigned'}},
      author:pr.user,parents:[{sha:parent}],files:[{status:'modified',filename,sha:head}]};
    if(url.includes('/git/trees/')) {
      const current=url.includes(revision);
      return {truncated:false,tree:[{type:'blob',path:filename,sha:current&&mode==='refresh'?revision:parent},
        {type:'blob',path:'docs/README.md',sha:current?revision:parent}]};
    }
    assert(url.includes('/contents/'));
    const data=defer?url.includes('package-lock')?lock:url.endsWith(head)?proposed:original:
      url.endsWith(parent)?mod.before:url.endsWith(head)?mod.after:refresh?mod.before:mod.current;
    return {type:'file',encoding:'base64',content:Buffer.from(data).toString('base64')};
  }
  const opts={repo,base,bot,db,request,cronJobs:mode==='mapped'?[filename]:[],write:mode!=='preview',emit:e=>statuses.push(e.status),
    refresh:async(p,paths)=>{assert.deepEqual(paths,[filename]);writes.push('refresh');return false;}};
  if(mode==='merged') await assert.rejects(q.run(opts),/changed during close/);
  else await q.run(opts);
  if(refresh) await q.run(opts);
  const recorded=!!db.prepare('SELECT 1 FROM failed_proposals WHERE head=?').get(head);
  assert.equal(recorded,mode==='docs'||mode==='refresh',mode);
  db.close();
  switch(mode){
    case 'close': return assert.deepEqual(writes,[{state:'closed'},'delete']);
    case 'merged': return assert.deepEqual(writes,[{state:'closed'}]);
    case 'defer': return assert.deepEqual(writes,[{state:'closed',title:'chore(deps): defer incompatible upgrade #1'},'delete']);
    case 'mapped':
    case 'green':
    case 'refresh': return assert.deepEqual(writes,['refresh']);
    case 'preview': assert.deepEqual(statuses,['preview superseded']); break;
  }
  assert.deepEqual(writes,[]);
}
(async()=>{
  for (const mode of ['mapped','unmapped','close','defer','preview','refresh','green','docs','unsigned','race','merged']) await scenario(mode);
  console.log('Verified dependency evidence, guarded cleanup, preview, races and bounded refresh');
})().catch(err=>{console.error(err);process.exitCode=1;});
