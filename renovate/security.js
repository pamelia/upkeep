const fs = require('node:fs');
const {join,dirname} = require('node:path');
const {createPublicKey,verify} = require('node:crypto');

const ecosystems = {npm:'npm',cargo:'rust',gomod:'go',pip_requirements:'pip',
  pep621:'pip',poetry:'pip','github-actions':'actions'};
function expedited(u,fixes) {
  const name=u.packageName||u.depName;
  return fixes.some(f=>f.Ecosystem===ecosystems[u.manager] && f.Name===name &&
    f.Version===u.newVersion && (f.Manifest===u.packageFile ||
      (u.manager==='npm' && f.Manifest===join(dirname(u.packageFile),'package-lock.json'))));
}

function allowed(u,policy,fixes,now) {
  if (policy.DenyPackages?.some(name=>name===u.depName || name===u.packageName)) return false;
  if (policy.PinDigests) {
    if (u.datasource==='docker' && !/^sha256:[a-f0-9]{64}$/.test(u.newDigest||'')) return false;
    if (u.manager==='github-actions' && u.datasource!=='docker' &&
        !/^[0-9a-f]{40}$/.test(u.newDigest||u.newValue||'')) return false;
  }
  if (policy.ExpediteAlerts && expedited(u,fixes)) {
    u.prPriority=100;
    return true;
  }
  if (!policy.MinimumAgeHours) return true;
  const time=Date.parse(u.releaseTimestamp);
  return Number.isFinite(time) && now-time>=policy.MinimumAgeHours*3600000;
}

// Verify the exact integrity string used by npm, with keys supplied by the
// operator independently of the registry. Never follow a lockfile URL.
async function signed(name,pkg,keys,lookup) {
  if (!/^(?:@[a-z0-9._-]+\/)?[a-z0-9._-]+$/.test(name) ||
      !/^\d+\.\d+\.\d+(?:[-+][\w.+-]+)?$/.test(pkg.version) ||
      !/^sha512-[A-Za-z0-9+/]{86}==$/.test(pkg.integrity) ||
      !pkg.resolved?.startsWith('https://registry.npmjs.org/')) return false;
  const {name:n,version,dist}=await lookup('https://registry.npmjs.org/'+encodeURIComponent(name)+'/'+pkg.version);
  if (n!==name || version!==pkg.version || dist?.integrity!==pkg.integrity ||
      dist.tarball!==pkg.resolved || !Array.isArray(dist.signatures)) return false;
  const payload=Buffer.from(name+'@'+version+':'+pkg.integrity);
  return dist.signatures.some(({sig})=>keys.some(key=>verify('sha256',payload,
    createPublicKey({key:Buffer.from(key,'base64'),format:'der',type:'spki'}),Buffer.from(sig,'base64'))));
}

async function verifyLocks(config,base,keys,lookup) {
  const artifacts=config.updatedArtifacts.filter(f=>/(^|\/)package-lock\.json$/.test(f.path));
  const required=new Set(config.upgrades.filter(u=>u.manager==='npm')
    .map(u=>join(dirname(u.packageFile),'package-lock.json')));
  for (const file of artifacts) {
    const before=base.get(file.path);
    const after=JSON.parse(file.contents).packages;
    if (!before || !after) return false;
    for (const [path,pkg] of Object.entries(after)) {
      if (!path) continue;
      const prev=before[path];
      if (prev && prev.version===pkg.version && prev.integrity===pkg.integrity && prev.resolved===pkg.resolved) continue;
      const name=path.split('node_modules/').pop();
      if (!path.startsWith('node_modules/') || !await signed(name,pkg,keys,lookup)) return false;
    }
    for (const u of config.upgrades.filter(u=>u.manager==='npm' && join(dirname(u.packageFile),'package-lock.json')===file.path)) {
      const pkg=after['node_modules/'+u.depName];
      if (!pkg || pkg.version!==u.newVersion || !await signed(u.depName,pkg,keys,lookup)) return false;
    }
    required.delete(file.path);
  }
  return required.size===0;
}

let context;
async function plan(target,files,read) {
  context=null;
  const policy=target.Security;
  if (!policy) return;
  const fixes=policy.ExpediteAlerts ? JSON.parse(fs.readFileSync('/run/upkeep/fixes.json')) : [];
  const base=new Map();
  if (policy.NPMKeys?.length) {
    for (const file of files.npm||[]) {
      const path=join(dirname(file.packageFile),'package-lock.json');
      const text=await read(path,'utf8');
      if (text) base.set(path,JSON.parse(text).packages);
    }
  }
  context={policy,fixes,base,now:Date.now()};
}
function filter(updates) {
  if (!context) return;
  const {policy,fixes,now}=context;
  updates.splice(0,updates.length,...updates.filter(u=>allowed(u,policy,fixes,now)));
}
async function permit(config) {
  if (!context) return true;
  const {policy,base,fixes,now}=context;
  if (!config.upgrades.every(u=>allowed(u,policy,fixes,now))) return false;
  if (!policy.NPMKeys?.length) return true;
  try {return await verifyLocks(config,base,policy.NPMKeys,require('./decisions.js').metadata);}
  catch {return false;}
}
module.exports={plan,filter,permit,allowed,signed,verifyLocks};
