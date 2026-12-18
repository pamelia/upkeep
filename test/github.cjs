const assert = require('node:assert/strict');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const {prepare} = require('/opt/upkeep/github.js');
const config = require('/opt/upkeep/propose.js');
assert.deepEqual(config.enabledManagers, ['cargo', 'bun', 'dockerfile', 'github-actions']);
assert.equal(config.packageRules.some(r => r.matchManagers?.includes('github-actions') && r.enabled === false), false);
assert.equal(config.allowScripts, false);
assert.equal(config.automerge, false);
const policy = JSON.parse(fs.readFileSync('/run/upkeep/target.json'));
const minor = {manager:'cargo',updateType:'minor'};
const major = {manager:'bun',updateType:'major'};
for (const [upgrades,approved] of [
  [[minor],true], [[minor,major],false], [[{...minor,manager:'npm'}],false],
  [[{...minor,updateType:'replacement'}],false], [[],false],
]) {
  const branch = {upgrades,updatedArtifacts:[]};
  prepare(branch);
  assert.equal(!!branch.commitMessage,approved);
}
assert.throws(()=>prepare({artifactErrors:[{}]}));
const branch = {upgrades:[major],updatedArtifacts:[]};
prepare(branch,{...policy,Merge:{Enabled:true,AllowMajor:true}});
assert.ok(branch.commitMessage);
process.chdir('/tmp');
const run=(file,...args)=>execFileSync(file,args,{encoding:'utf8'});
// Exercise lockfile refresh without using a registry or compiling project code.
run('cargo','new','--vcs','none','demo');
run('cargo','new','--lib','--vcs','none','dep');
process.chdir('/tmp/demo');
fs.appendFileSync('Cargo.toml','dep = { path = "../dep" }\n');
run('cargo','generate-lockfile','--offline');
fs.writeFileSync('../dep/Cargo.toml',fs.readFileSync('../dep/Cargo.toml','utf8').replace('0.1.0','0.1.1'));
run('cargo','update','--offline','--workspace');
assert.match(fs.readFileSync('Cargo.lock','utf8'), /name = "dep"\nversion = "0.1.1"/);
fs.writeFileSync('../dep/package.json',JSON.stringify({name:'dep',version:'1.0.0'}));
fs.writeFileSync('package.json',JSON.stringify({name:'demo',dependencies:{dep:'file:../dep'}}));
fs.writeFileSync('bun.lock',JSON.stringify({lockfileVersion:1,workspaces:{'':{name:'demo'}},packages:{}}));
run('bun','install','--ignore-scripts','--lockfile-only');
const contents=fs.readFileSync('bun.lock','utf8');
assert.match(contents,/dep@file/);
branch.updatedArtifacts=[{path:'bun.lock',type:'addition',contents}];
prepare(branch);
assert.equal(branch.updatedArtifacts[1].path,'bun.nix');
assert.equal(branch.updatedArtifacts[1].contents,run('bun2nix'));
assert.throws(()=>prepare({...branch,updatedArtifacts:[{path:'bun.lock',type:'addition',contents:'invalid'}]}));
