// Run inside a single repository's worker. This module has no signing key,
// Kubernetes access, or authority to promote. Only the coordinator merges.
const {DatabaseSync} = require('node:sqlite');
const {isDeepStrictEqual: same} = require('node:util');
const {execFileSync} = require('node:child_process');
const {createHash} = require('node:crypto');
const fs = require('node:fs');
const preflight = require('./preflight.js');
const {basename,dirname,join} = require('node:path');
const sha = /^[a-f0-9]{40}$/;
const branch = /^mp\/upkeep\/[a-zA-Z0-9._/-]+$/;
const digest = value => createHash('sha256').update(value).digest('hex');
const lockName = 'package-lock.json';

function eligible(pr, repo, bot, base) {
  return pr.state==='open' && !pr.draft && !pr.merged && pr.number>0 &&
    pr.user?.login===bot && pr.head.repo?.full_name===repo && pr.base.repo?.full_name===repo &&
    pr.base.ref===base && pr.head.ref!==base && branch.test(pr.head.ref) && sha.test(pr.head.sha) &&
    pr.labels?.length===0 && !pr.assignees?.length && !pr.requested_reviewers?.length &&
    !pr.requested_teams?.length && pr.commits===1 && pr.changed_files>=1 && pr.changed_files<=3;
}

function verified(pr, commit) {
  return commit.sha===pr.head.sha && commit.commit?.verification?.verified===true &&
    commit.author?.login===pr.user.login && commit.parents?.length===1 && sha.test(commit.parents[0].sha) &&
    commit.files?.length===pr.changed_files && commit.files.every(f=>f.status==='modified' &&
      /^[\w-][\w./-]*$/.test(f.filename) && !f.filename.includes('..') &&
      !f.filename.includes('.sops.') && !f.filename.includes('/.') &&
      /^(go\.mod|go\.sum|package(-lock)?\.json|Dockerfile|[\w-]+\.ya?ml)$/.test(basename(f.filename)));
}

function delta(before,after) {
  return Object.keys({...before,...after}).filter(k=>!same(before[k],after[k]));
}

// A replacement lock must include every changed package entry, including
// deletions. A shared package name or a higher version alone proves nothing.
function containsLock(original,proposed,replacement) {
  const [a,b,c]=[original,proposed,replacement].map(JSON.parse);
  const {packages:old,...meta}=a, {packages:next,...newMeta}=b;
  if (!old||!next||!c.packages||!same(meta,newMeta)) return false;
  const keys=delta(old,next);
  return keys.length>0 && keys.every(k=>k.startsWith('node_modules/') && same(next[k],c.packages[k]));
}

// Go tidy often edits adjacent requirements. Only compare complete lines
// for version-only module updates with their matching checksum delta.
function goIncluded(changes) {
  const module=changes.find(f=>basename(f.file)==='go.mod');
  if (!module||!changes.every(f=>dirname(f.file)===dirname(module.file)&&['go.mod','go.sum'].includes(basename(f.file)))) return false;
  const names=new Set();
  for (const f of [module,...changes.filter(x=>x!==module)]) {
    const [before,after,now]=[f.before,f.after,f.current].map(s=>s.split('\n'));
    const minus=before.filter(s=>!after.includes(s)), plus=after.filter(s=>!before.includes(s));
    if (new Set(before).size-before.length!==new Set(after).size-after.length ||
        !same(before.filter(s=>!minus.includes(s)),after.filter(s=>!plus.includes(s)))) return false;
    if (f===module) {
      if (!minus.length||plus.length!==minus.length) return false;
      const parse=line=>/^\s*(?:require\s+)?([\w./-]+)\s+v[\w.+-]+( \/\/ indirect)?$/.exec(line);
      for(const [i,line] of minus.entries()) {
        const old=parse(line), next=parse(plus[i]);
        if (!old||!next||old[1]!==next[1]||old[2]!==next[2]||names.has(next[1])) return false;
        names.add(next[1]);
      }
    } else if (![...minus,...plus].every(s=>names.has(s.split(' ')[0]))) return false;
    if (!plus.every(s=>now.includes(s))||minus.some(s=>now.includes(s))) return false;
  }
  return true;
}

function waiting(change,rows,lock) {
  const a=JSON.parse(change.before),b=JSON.parse(change.after);
  const sections=delta(a,b);
  if (sections.length!==1 || !['dependencies','devDependencies','optionalDependencies','peerDependencies'].includes(sections[0])) return false;
  const section=sections[0], names=delta(a[section],b[section]);
  if (names.length!==1 || !Object.hasOwn(a[section],names[0]) ||
      JSON.parse(change.current)[section]?.[names[0]]!==a[section][names[0]]) return false;
  const name=names[0];
  return rows.some(r=>r.package===name && r.file===change.file && r.requested===b[section][name] &&
    r.manifest===digest(change.current) && r.lockfile===digest(lock));
}

function store(path) {
  const db=new DatabaseSync(path);
  db.exec(`PRAGMA busy_timeout=2000;
    CREATE TABLE IF NOT EXISTS queue (
      pr INTEGER PRIMARY KEY, head TEXT, base TEXT, status TEXT, checked INTEGER);
    CREATE TABLE IF NOT EXISTS refreshes (
      id TEXT PRIMARY KEY, attempted INTEGER);
    DELETE FROM refreshes WHERE attempted<unixepoch()-604800;
    DELETE FROM queue WHERE checked<unixepoch()-2592000;`);
  preflight.init(db);
  return db;
}

function github(token) {
  return async function request(url,method='GET',body) {
    const r=await fetch('https://api.github.com'+url,{method,signal:AbortSignal.timeout(12000),
      headers:{'User-Agent':'upkeep','Authorization':'Bearer '+token,'Content-Type':'application/json'},
      redirect:'error',body:body?JSON.stringify(body):undefined});
    if (!r.ok) throw Error('GitHub '+method+' HTTP '+r.status);
    const v=await r.json();
    if (v.errors?.length) throw Error('GitHub rejected ref transaction');
    return v;
  };
}

async function close(request,repo,pr,reason) {
  const path='/repos/'+repo+'/pulls/'+pr.number;
  // Deferred PR titles must not suppress a future compatible retry in Renovate.
  const body={state:'closed'};
  if (reason==='deferred') body.title='chore(deps): defer incompatible upgrade #'+pr.number;
  const result=await request(path,'PATCH',body);
  if (result.state!=='closed'||result.merged||result.head.sha!==pr.head.sha||result.head.ref!==pr.head.ref) {
    throw Error('pull request changed during close');
  }
  await removeRef(request,pr);
}

async function removeRef(request,pr) {
  const result=await request('/graphql','POST',{
    query:'mutation($input:UpdateRefsInput!){updateRefs(input:$input){clientMutationId}}',
    variables:{input:{repositoryId:pr.head.repo.node_id,refUpdates:[{
      name:'refs/heads/'+pr.head.ref,beforeOid:pr.head.sha,afterOid:'0'.repeat(40),
    }]}},
  });
  if (!result.data?.updateRefs) throw Error('branch deletion not confirmed');
}

async function run({repo,base,bot,request,db,write,refresh,emit,cronJobs=[]}) {
  const prefix='/repos/'+repo;
  const tip=async()=> (await request(prefix+'/git/ref/heads/'+base)).object.sha;
  const revision=await tip();
  if (!sha.test(revision)) throw Error('invalid base');
  const list=await request(prefix+'/pulls?state=open&per_page=100&base='+encodeURIComponent(base));
  const owned=list.filter(p=>p.user?.login===bot&&branch.test(p.head.ref)).sort((a,b)=>a.number-b.number);
  // Cache only immutable identities and dispositions. Never persist source or API responses.
  const saved=db.prepare('SELECT * FROM queue WHERE pr=?');
  function report(p,status) {
    const old=saved.get(p.number);
    db.prepare('INSERT OR REPLACE INTO queue VALUES(?,?,?,?,unixepoch())').run(p.number,p.head.sha,revision,status);
    if (old?.head!==p.head.sha||old.status!==status) emit({pr:p.number,head:p.head.sha,status});
  }
  const pull=number=>request(prefix+'/pulls/'+number);
  const file=async(path,rev)=>{
    const entry=await request(prefix+'/contents/'+path+'?ref='+rev);
    if (entry.type!=='file'||entry.encoding!=='base64'||!entry.content) throw Error('missing blob');
    return Buffer.from(entry.content,'base64').toString('utf8');
  };
  const signed=async p=>{
    if (!eligible(p,repo,bot,base)) return;
    const commit=await request(prefix+'/commits/'+p.head.sha);
    if (verified(p,commit)) return commit;
  };
  const fresh=async p=>{
    const current=await pull(p.number);
    return eligible(current,repo,bot,base)&&current.head.sha===p.head.sha&&current.head.ref===p.head.ref&&
      (await tip())===revision;
  };
  const stamp=digest(JSON.stringify(owned.map(p=>[p.number,p.head.sha])));
  let mutation=false;
  async function inspect(item) {
    const prev=saved.get(item.number);
    const id=digest([revision,stamp,write].join('/'));
    const sameInputs=prev?.head===item.head.sha&&prev.base===id;
    if (sameInputs && prev.status==='needs review' && prev.checked>Date.now()/1000-600) return;
    const p=await pull(item.number);
    const commit=await signed(p);
    if (!commit) return;
    const check=await request(prefix+'/commits/'+p.head.sha+'/check-runs?check_name=upgrade-gate&filter=latest');
    const gate=check.total_count===1 && check.check_runs.length===1 && check.check_runs[0];
    const trusted=gate?.name==='upgrade-gate'&&gate.head_sha===p.head.sha&&gate.app?.id===15368&&gate.status==='completed';
    const failure=trusted&&gate.conclusion==='failure';
    const parent=commit.parents[0].sha;
    const stale=parent!==revision;
    const paths=commit.files.map(f=>f.filename);
    const single=paths.length===1 && basename(paths[0]);
    const changes=[];
    let reason,other;
    if (stale || failure && ['package.json',lockName].includes(single)) {
      for (const path of paths) {
        const before=await file(path,parent),after=await file(path,p.head.sha);
        changes.push({file:path,before,after,current:stale?await file(path,revision):before});
      }
      if (stale && (changes.every(f=>f.current===f.after)||goIncluded(changes))) reason='superseded';
      if (single===lockName) {
        const f=changes[0];
        if (stale && containsLock(f.before,f.after,f.current)) reason='superseded';
        if (!reason && failure) {
          for (const item of owned.filter(x=>x.number>p.number)) {
            const candidate=await pull(item.number);
            const replacement=await signed(candidate);
            if (!replacement||![revision,parent].includes(replacement.parents[0].sha)||!replacement.files.some(x=>x.filename===f.file)) continue;
            if (containsLock(f.before,f.after,await file(f.file,candidate.head.sha))) {
              other=candidate;
              reason='superseded';
              break;
            }
          }
        }
      }
      if (!reason && failure && single==='package.json' && db.prepare("SELECT 1 FROM sqlite_master WHERE name='blocked_inputs'").get()) {
        const rows=db.prepare(`SELECT b.* FROM blocked_inputs b JOIN decisions d ON d.id=b.id
          WHERE d.status='waiting' AND d.fingerprint=b.fingerprint AND d.checked>unixepoch()-86400`).all();
        if (rows.length && waiting(changes[0],rows,await file(join(dirname(paths[0]),lockName),revision))) reason='deferred';
      }
    }
    if (trusted && gate.conclusion==='success') {
      db.prepare('DELETE FROM failed_proposals WHERE head=?').run(p.head.sha);
    }
    const held=failure && !reason && await preflight.failed(db,request,prefix,commit,revision);
    // Limit YAML refresh to a single mapped CronJob. The coordinator still
    // verifies the complete diff and requires CI on the replacement head.
    const cronJob=paths.length===1 && cronJobs.includes(paths[0]) && trusted && gate.conclusion==='success';
    const rebuild=!reason && !held && stale && (p.mergeable===false || p.mergeable_state==='behind' || trusted&&gate.conclusion==='success'&&p.mergeable_state==='clean') &&
      (cronJob || paths.every(f=>['go.mod','go.sum','package.json',lockName,'Dockerfile'].includes(basename(f))));
    if (reason||rebuild) {
      if (!write) {report(p,'preview '+(reason||'refresh'));return;}
      if (mutation || !await fresh(p) || other&&!await fresh(other)) return;
      if (reason) {
        await close(request,repo,p,reason);
        report(p,reason);
      } else {
        const key=digest([p.number,p.head.sha,revision].join('/'));
        if (!db.prepare('INSERT OR IGNORE INTO refreshes VALUES(?,unixepoch())').run(key).changes) return;
        let changed;
        try { changed=await refresh(p,paths); }
        catch (err) {
          report(p,'refresh needs review');
          throw err;
        }
        report(p,changed?'refreshed':'refresh needs review');
      }
      mutation=true;
    } else {
      report(p,failure?'needs review':'tracked');
      db.prepare('UPDATE queue SET base=? WHERE pr=?').run(id,p.number);
    }
  }
  let failure;
  for (const item of owned) {
    try { await inspect(item); }
    catch (err) {
      // Keep reading the rest of the queue, but never issue another write
      // after a failed request whose outcome might be unknown.
      mutation=true;
      failure=err;
    }
  }
  if (failure) throw failure;
}

async function main(){
  const repo=process.env.UPKEEP_REPOSITORY,base=process.env.UPKEEP_BRANCH;
  const bot=fs.readFileSync('/run/upkeep/bot','utf8');
  if(!/^[\w.-]+\/[\w.-]+$/.test(repo)||!/^[-\w.]+$/.test(base)||!/^[-\w]+\[bot\]$/.test(bot)) throw Error('invalid queue identity');
  const request=github(fs.readFileSync('/run/upkeep/token','utf8').trim());
  const write=process.env.UPKEEP_QUEUE==='apply' && process.env.UPKEEP_PROPOSE==='true';
  const db=store('/decisions/upkeep.db');
  async function refresh(p,paths) {
    // Limit this execution to an already open, unchanged, signed proposal.
    fs.rmSync('/tmp/renovate',{recursive:true,force:true});
    execFileSync('renovate',[],{timeout:170000,stdio:'ignore',env:{...process.env,
      UPKEEP_REFRESH_BRANCH:p.head.ref,UPKEEP_REFRESH_HEAD:p.head.sha,UPKEEP_REFRESH_PR:String(p.number),
      UPKEEP_REFRESH_PATHS:JSON.stringify(paths),RENOVATE_AUTOMERGE:'false'}});
    const updated=await request('/repos/'+repo+'/pulls/'+p.number);
    return updated.state==='open'&&updated.head.sha!==p.head.sha;
  }
  const cronJobs=JSON.parse(process.env.UPKEEP_CRONJOB_MANIFESTS || '[]');
  if (!Array.isArray(cronJobs)) throw Error('invalid CronJob manifests');
  await run({repo,base,bot,request,db,write,refresh,cronJobs,emit:event=>{
    if(event.status!=='tracked') console.log(JSON.stringify(event));
  }});
}
if(require.main===module) main().catch(err=>{
  console.error('Queue reconciliation failed',/^GitHub /.test(err.message)?err.message:'');
  process.exitCode=1;
});
module.exports={eligible,verified,containsLock,goIncluded,waiting,run,store,removeRef};
