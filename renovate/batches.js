const {createHash} = require('node:crypto');
const {dirname,join} = require('node:path');
const fs = require('node:fs');

// Never use an editable PR title, body or branch as evidence of membership.
function id(updates) {
  const members = updates.map(u=>JSON.stringify([u.manager,u.packageFile,u.depName,
    u.currentValue,u.currentDigest,u.newValue,u.newVersion,u.newDigest,u.updateType]));
  return createHash('sha256').update(JSON.stringify(members.sort())).digest('hex');
}

function partition(updates,groups,failed) {
  // Overlapping groups form one indivisible set, independent of registry order.
  const units = [];
  for (const update of updates) {
    const keys = new Set([update.depName]);
    for (const [i,g] of groups.entries()) if (g.includes(update.depName)) keys.add(i);
    const members=[update];
    for (let i=units.length-1;i>=0;i--) {
      if (![...units[i].keys].some(k=>keys.has(k))) continue;
      for (const k of units[i].keys) keys.add(k);
      members.push(...units.splice(i,1)[0].members);
    }
    units.push({keys,members});
  }
  units.sort((a,b)=>id(a.members).localeCompare(id(b.members)));
  function visit(parts,child) {
    const batch = parts.flatMap(p=>p.members);
    const key = id(batch);
    if (parts.length>1 && failed.has(key)) {
      const mid = Math.floor(parts.length/2);
      visit(parts.slice(0,mid),true);
      visit(parts.slice(mid),true);
    } else if (child) {
      for (const u of batch) u.branchName='mp/upkeep/split-'+key.slice(0,24);
    }
  }
  visit(units,false);
}

// Only move a peer provider with an already-selected consumer in the same
// branch. Re-evaluate chains when a consumer is itself blocked.
async function resolve(updates, read, lookup) {
  const {peers} = require('./decisions.js');
  const groups = [['react','react-dom','@types/react','@types/react-dom'],
    updates.map(u=>u.depName).filter(n=>/^(eslint$|@eslint\/js$|eslint-plugin-|typescript-eslint$)/.test(n)),
    updates.map(u=>u.depName).filter(n=>/^k8s\.io\//.test(n))];
  for (const [file,items] of Map.groupBy(updates.filter(u=>u.manager==='npm'),u=>u.packageFile)) {
    const raw=await read(join(dirname(file),'package-lock.json'),'utf8');
    const packages=raw && JSON.parse(raw).packages;
    if (!packages) continue;
    const semver=require('/usr/local/lib/node_modules/npm/node_modules/semver');
    const candidates=new Map();
    for (const [name,choices] of Map.groupBy(items,u=>u.depName)) {
      if (choices.length===1 && semver.valid(choices[0].newVersion)) candidates.set(name,choices[0]);
    }
    let previous;
    do {
      previous=candidates.size;
      for (const [name,u] of candidates) {
        let result;
        try { result=await peers(packages,name,u.newVersion,candidates,lookup); }
        catch { result={blocked:'missing peer metadata'}; }
        if (result.blocked) {
          candidates.delete(name);
          updates.splice(updates.indexOf(u),1);
          console.info('Deferring incompatible npm update',file,name,u.newVersion);
        } else if (result.group.length) groups.push([name,...result.group]);
      }
    } while (previous!==candidates.size);
  }
  return groups;
}

let context;
async function plan(config,files,target,revision,read) {
  context=null;
  if (!target.SplitFailedBatches) return;
  const evidence=JSON.parse(fs.readFileSync('/run/upkeep/failed.json'));
  const failed=new Set(Object.keys(evidence).filter(id=>evidence[id]===revision));
  const decisions=require('./decisions.js');
  decisions.open(':memory:');
  for (const file of files.dockerfile||[]) await decisions.pythonPlan(file,read);
  config.packageRules.push({matchManagers:['dockerfile'],matchPackageNames:['python'],separateMultipleMinor:false});
  context={target,failed,read};
}
async function split(updates) {
  if (!context) return;
  const {target,failed,read}=context;
  const {metadata}=require('./decisions.js');
  const kept=new Set();
  for (const items of Map.groupBy(updates,u=>u.branchName).values()) {
    const groups=await resolve(items,read,metadata);
    partition(items,groups.concat(target.CompatibilityGroups||[]),failed);
    for (const u of items) kept.add(u);
  }
  updates.splice(0,updates.length,...updates.filter(u=>kept.has(u)));
}
module.exports={plan,split,id,partition,resolve};
