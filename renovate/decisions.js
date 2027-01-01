// Loaded only by the continuous worker in the pinned Renovate image.
// No credentials, source, error messages or registry payloads enter SQLite.
const fs = require('node:fs');
const preflight = require('./preflight.js');
const cuenv = require('./cuenv.js');
const {normalize} = require('./hashes.js');
const {join, dirname, basename} = require('node:path');
const {createHash} = require('node:crypto');
const {DatabaseSync} = require('node:sqlite');
const {execFileSync} = require('node:child_process');
const semver = require('/usr/local/lib/node_modules/npm/node_modules/semver');
const hash = value => createHash('sha256').update(JSON.stringify(value)).digest('hex');
const cache = new Map();
const manifests = new Map();
const key = (file, name, version) => hash([file, name, version]);
let db, source;

function open(path) {
  db = new DatabaseSync(path);
  preflight.init(db);
  db.exec(`CREATE TABLE IF NOT EXISTS decisions(
    id TEXT PRIMARY KEY, file TEXT, package TEXT, target TEXT, fingerprint TEXT,
    status TEXT, detail TEXT, checked INTEGER);
    CREATE TABLE IF NOT EXISTS blocked_inputs (
      id TEXT PRIMARY KEY, file TEXT, package TEXT, requested TEXT, manifest TEXT, lockfile TEXT, fingerprint TEXT);
    DELETE FROM decisions WHERE checked < unixepoch()-2592000;
    DELETE FROM blocked_inputs WHERE id NOT IN (SELECT id FROM decisions WHERE status='waiting');`);
}
function remember(item, status, detail) {
  const {id, file, name, version, fingerprint} = item;
  const previous = db.prepare('SELECT status,detail FROM decisions WHERE id=?').get(id);
  db.prepare('INSERT OR REPLACE INTO decisions VALUES(?,?,?,?,?,?,?,unixepoch())')
    .run(id,file,name,version,fingerprint,status,detail);
  if (previous?.status === status && previous.detail === detail) return;
  const row = {file, package:name, version, status, detail};
  fs.appendFileSync('/tmp/decisions.jsonl', JSON.stringify(row)+'\n',{mode:0o600});
}
function recent(item) {
  return db.prepare('SELECT status,detail FROM decisions WHERE id=? AND fingerprint=? AND checked>unixepoch()-86400')
    .get(item.id,item.fingerprint);
}
function metadata(url) {
  if (!cache.has(url)) cache.set(url, (async () => {
    const res = await fetch(url,{signal:AbortSignal.timeout(10000),redirect:'error'});
    if (!res.ok) throw Error('registry lookup failed');
    return await res.json();
  })());
  return cache.get(url);
}
const stable = u => semver.valid(u.newVersion) && !semver.prerelease(u.newVersion)
  && !u.isPending && !u.isUnstable && !u.isRollback;
const peer = (pkg, name, version) => {
  const range = pkg?.peerDependencies?.[name];
  return range && !semver.satisfies(version,range) ? range : null;
};

// Walk installed peers, including transitive consumers. Only substitute a
// direct consumer if Renovate has actually selected a compatible upgrade.
async function peers(packages, name, version, candidates, lookup) {
  const group = [];
  for (const [path,pkg] of Object.entries(packages)) {
    const range = peer(pkg,name,version);
    if (!range) continue;
    const consumer = path.split('node_modules/').pop();
    const update = candidates.get(consumer);
    if (update && path === 'node_modules/'+consumer && pkg.resolved?.startsWith('https://registry.npmjs.org/') &&
        /^(?:@[a-z0-9._-]+\/)?[a-z0-9._-]+$/.test(consumer)) {
      const next = await lookup('https://registry.npmjs.org/'+encodeURIComponent(consumer)+'/'+update.newVersion);
      if (next.version === update.newVersion && !peer(next,name,version)) {
        group.push(consumer);
        continue;
      }
    }
    return {blocked:consumer+' '+pkg.version+' requires '+name+' '+range};
  }
  return {group};
}

async function npmPlan(config, file, read) {
  const path=file.packageFile;
  if (basename(path)!=='package.json') return;
  // Invalidate prior evidence even when lookup no longer offers the update.
  db.prepare('DELETE FROM blocked_inputs WHERE file=?').run(path);
  const lock=await read(join(dirname(path),'package-lock.json'),'utf8');
  if (!lock) return;
  const manifest=await read(path,'utf8');
  const packages=JSON.parse(lock).packages;
  if (!packages || !manifest) return;
  const candidates=new Map();
  for (const d of file.deps) {
    const eligible=d.updates.filter(stable);
    if (eligible.length===1) candidates.set(d.depName,eligible[0]);
  }
  const fingerprint=hash([manifest,lock,[...candidates].map(([n,u])=>[n,u.newVersion])]);
  manifests.set(path,{manifest,lock,fingerprint});
  for (const d of file.deps) {
    for (const u of [...d.updates].filter(stable)) {
      const name=d.depName,version=u.newVersion;
      const item={id:key(path,name,version),file:path,name,version,fingerprint};
      function evidence() {
        if (typeof u.newValue!=='string' || !u.newValue || u.newValue===d.currentValue) return;
        const hashFile=s=>createHash('sha256').update(s).digest('hex');
        db.prepare('INSERT OR REPLACE INTO blocked_inputs VALUES(?,?,?,?,?,?,?)')
          .run(item.id,path,name,u.newValue,hashFile(manifest),hashFile(lock),fingerprint);
      }
      const prev=recent(item);
      if (prev && ['waiting','lockfile'].includes(prev.status)) {
        if (prev.status==='waiting') evidence();
        d.updates=d.updates.filter(x=>x!==u);
        continue;
      }
      let result;
      try { result=await peers(packages,name,version,candidates,metadata); }
      catch { result={blocked:'peer metadata unavailable'}; }
      if (result.blocked) {
        if (!result.blocked.endsWith('unavailable')) evidence();
        remember(item,result.blocked.endsWith('unavailable')?'retry':'waiting',result.blocked);
        d.updates=d.updates.filter(x=>x!==u);
      } else if (result.group.length) {
        const members=[name,...result.group];
        // Extend an existing group (for example a tooling suite) across
        // major and lockfile-only updates instead of fragmenting it.
        const existing=config.packageRules.find(rule=>rule.groupName && rule.matchManagers?.includes('npm')
          && rule.matchPackageNames?.includes(name) && (!rule.matchUpdateTypes||rule.matchUpdateTypes.includes(u.updateType)));
        const suite=existing?.matchPackageNames.filter(n=>!n.includes('*')&&candidates.has(n))||[];
        members.push(...suite.filter(n=>!members.includes(n)));
        const slug=existing&&u.updateType==='major' ? 'major-'+existing.groupName.toLowerCase().replace(/ /g,'-') : undefined;
        // A repository batch already includes these peers. A narrower rule
        // would accidentally split them back out of that branch.
        if (process.env.UPKEEP_BATCH_MODE !== 'all') config.packageRules.push({matchManagers:['npm'],matchFileNames:[path],matchPackageNames:members,
          groupName:existing?.groupName||name+' peers',...(slug?{groupSlug:slug}:{}),additionalBranchPrefix:'{{parentDir}}-',separateMajorMinor:false});
        remember(item,'coordinated',result.group.map(n=>n+' '+candidates.get(n).newVersion).join(', '));
      } else if (db.prepare('SELECT 1 FROM decisions WHERE id=?').get(item.id)) {
        remember(item,'ready','peer constraints satisfied');
      }
    }
  }
}

// Only evaluate exact, hashed wheel-only requirements for the known target.
// Unsupported formats stay with CI. A hash match alone cannot certify runtime compatibility.
function wheel(filename, minor) {
  const tags=filename.replace(/\.whl$/,'').split('-').slice(-3);
  if (!filename.endsWith('.whl')||tags.length!==3) return false;
  const [py,abi,platform]=tags;
  if (!platform.split('.').some(p=>p==='any'||/^manylinux(?:1|2010|2014|_2_(?:[0-9]|[12][0-9]|3[0-6]))_x86_64$/.test(p))) return false;
  return py.split('.').some(t=>t==='py3'||t==='py3'+minor||
    (t==='cp3'+minor&&['none','cp3'+minor].includes(abi))||
    (abi==='abi3'&&/^cp3\d+$/.test(t)&&Number(t.slice(3))<=minor));
}
function pins(text) {
  const rows=text.replace(/\\\r?\n/g,' ').split(/\r?\n/).map(x=>x.split('#')[0].trim()).filter(Boolean);
  return rows.map(line=>{
    const m=/^([\w.-]+)==([\w.]+)((?:\s+--hash=sha256:[a-f0-9]{64})+)$/.exec(line);
    if (m) return {name:m[1],version:m[2],hashes:m[3].match(/[a-f0-9]{64}/g)};
  });
}
// Pair only unambiguous exact inputs with the final hashed artifact. Never
// infer direct dependencies from the lock or replace an independent input edit.
function hashedVersions(text) {
  const result=new Map();
  for (const pin of pins(text)) {
    if (!pin || result.has(normalize(pin.name))) return;
    result.set(normalize(pin.name),pin.version);
  }
  return result;
}
function syncPythonInputs(config,source) {
  for (const lock of config.updatedArtifacts) {
    if (lock.type!=='addition' || basename(lock.path)!=='requirements.txt' ||
        !config.upgrades.some(u=>u.manager==='pip_requirements' && u.packageFile===lock.path)) continue;
    const path=join(dirname(lock.path),'requirements.in');
    if (config.updatedPackageFiles.some(f=>f.path===path) || config.updatedArtifacts.some(f=>f.path===path)) continue;
    const input=source.tree.find(f=>f.path===path);
    if (!input) continue;
    const original=source.tree.find(f=>f.path===lock.path);
    const [base,raw]=source.read([original,input]);
    const before=hashedVersions(base.toString()), after=hashedVersions(lock.contents);
    if (!before || !after) continue;
    const text=raw.toString();
    if (!raw.equals(Buffer.from(text)) || /\\\r?\n/.test(text)) continue;
    const seen=new Set();
    const contents=text.replace(/^([ \t]*([\w.-]+)[ \t]*==[ \t]*)([\w.]+)(?=[ \t]*(?:#.*)?\r?$)/gm,
      (line,prefix,name,version)=>{
        const key=normalize(name);
        if (seen.has(key)) throw Error('duplicate Python input');
        seen.add(key);
        if (before.get(key)!==version || !after.has(key)) return line;
        return prefix+after.get(key);
      });
    if (contents!==text) config.updatedArtifacts.push({type:'addition',path,contents});
  }
}
async function pythonPlan(file,read) {
  const path=file.packageFile;
  const deps=file.deps.filter(d=>d.depName==='python'&&/^3\.\d+-slim-bookworm$/.test(d.currentValue));
  if (!deps.length) return;
  const docker=await read(path,'utf8');
  const text=await read(join(dirname(path),'requirements.txt'),'utf8');
  const requirements=text&&pins(text);
  const supported=!!(requirements?.length && requirements.length<=100 && requirements.every(Boolean)
    && /pip install .*--require-hashes .*--only-binary=:all: .*-r requirements\.txt/.test(docker));
  for (const d of deps) {
    const choices=d.updates.filter(x=>/^3\.\d+-slim-bookworm$/.test(x.newValue)&&!x.isPending)
      .sort((a,b)=>parseInt(b.newValue.slice(2))-parseInt(a.newValue.slice(2)));
    if (!choices.length) continue;
    let selected;
    const fingerprint=hash([docker,text]);
    for (const u of choices.slice(0,3)) {
      if (!supported) {selected=u;break;}
      const item={file:path,name:d.depName,version:u.newValue,id:key(path,d.depName,u.newValue),fingerprint};
      const prev=recent(item);
      if (prev?.status==='waiting') continue;
      if (prev?.status==='ready') {selected=u;break;}
      let blocker;
      try {
        for (const pin of requirements) {
          const info=await metadata('https://pypi.org/pypi/'+pin.name+'/'+pin.version+'/json');
          if (!info.urls.some(x=>!x.yanked&&pin.hashes.includes(x.digests.sha256)&&wheel(x.filename,parseInt(u.newValue.slice(2))))) {
            blocker=pin.name+' '+pin.version+' lacks a matching hashed wheel';
            break;
          }
        }
      } catch {
        remember(item,'retry','wheel metadata unavailable');
        break;
      }
      remember(item,blocker?'waiting':'ready',blocker||'matching Linux wheels');
      if (!blocker) {selected=u;break;}
    }
    d.updates=d.updates.filter(u=>u===selected||!/^3\.\d+-slim-bookworm$/.test(u.newValue));
  }
}

async function plan(config,files,read,root,revision,cacheDir) {
  source=preflight.checkout(root,revision,cacheDir);
  open('/decisions/upkeep.db');
  for (const file of files.npm||[]) await npmPlan(config,file,read);
  for (const file of files.dockerfile||[]) await pythonPlan(file,read);
  // Only lookup needs multiple minor candidates. Retain the original branch identity.
  config.packageRules.push({matchManagers:['dockerfile'],matchPackageNames:['python'],separateMultipleMinor:false});
}

// Validate the actual generated lock and manifest immediately before the
// platform commit. Never copy .npmrc or run scripts from the checkout.
function validate(manifest,lock) {
  const dir=fs.mkdtempSync('/tmp/upkeep-ci-');
  try {
    const pkg=JSON.parse(manifest);
    const parsed=JSON.parse(lock);
    if (pkg.workspaces || !parsed.packages) return true;
    if (Object.values(parsed.packages).some(p=>p.resolved&&!p.resolved.startsWith('https://registry.npmjs.org/'))) return false;
    fs.writeFileSync(join(dir,'package.json'),manifest);
    fs.writeFileSync(join(dir,'package-lock.json'),lock);
    execFileSync('npm',['ci','--dry-run','--ignore-scripts','--strict-peer-deps','--offline','--no-audit','--no-fund'],{
      cwd:dir,env:{PATH:process.env.PATH,HOME:dir,npm_config_userconfig:'/dev/null'},timeout:60000,stdio:'ignore'});
    return true;
  } catch {return false;}
  finally {fs.rmSync(dir,{recursive:true,force:true});}
}
function permit(config, reportCuenv) {
  let ok=!config.artifactErrors?.length;
  if (ok) {
    try { syncPythonInputs(config,source); }
    catch { return false; }
  }
  const changes=config.updatedPackageFiles.concat(config.updatedArtifacts);
  for (const [path,base] of manifests) {
    const lockPath=join(dirname(path),'package-lock.json');
    const pkg=changes.find(f=>f.path===path),lock=changes.find(f=>f.path===lockPath);
    if (!pkg&&!lock) continue;
    if (ok && lock && validate(pkg?.contents??base.manifest,lock.contents)) continue;
    ok=false;
    for (const u of config.upgrades.filter(u=>u.packageFile===path)) {
      const name=u.depName,version=u.newVersion||u.newValue;
      remember({id:key(path,name,version),file:path,name,version,fingerprint:base.fingerprint},
        'lockfile','lockfile validation failed');
    }
  }
  const permitted = ok && preflight.check(db,source,changes,(file,status,fingerprint)=>{
    const detail=status==='waiting'?'go mod tidy would change the proposed files':'Go preflight unavailable';
    for (const u of config.upgrades.filter(u=>u.packageFile===file)) {
      const name=u.depName,version=u.newVersion||u.newValue;
      remember({id:key(file,name,version),file,name,version,fingerprint},status,detail);
    }
  });
  if (!permitted) return false;
  const result = cuenv.check(source,changes);
  if (result === 'skip') return true;
  reportCuenv(result);
  const detail = result === 'ready' ? 'cuenv preflight passed' :
    result === 'failed' ? 'cuenv preflight failed' : 'cuenv preflight unavailable';
  // A task failure may be transient. Retry next scan and keep cuenv outcomes
  // separate from peer constraints and proven incompatibilities.
  for (const u of config.upgrades) {
    const file=u.packageFile, name=u.depName, version=u.newVersion||u.newValue;
    if (!file || !name || !version) continue;
    const id=hash(['cuenv',file,name,version]);
    remember({id,file,name,version,fingerprint:id}, result==='ready'?'ready':'retry', detail);
  }
  return result === 'ready';
}
module.exports={metadata,open,plan,permit,peers,pins,syncPythonInputs,wheel,validate,remember,recent,npmPlan,pythonPlan};
