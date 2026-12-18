const assert = require('node:assert/strict');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const eco = require('/opt/upkeep/ecosystems.js');
const {prepare} = require('/opt/upkeep/github.js');
const cfg = require('/opt/upkeep/propose.js');
assert.deepEqual(cfg.enabledManagers,['pip_requirements','pep621','poetry','terraform','docker-compose','helmv3','helm-values','npm','nix','custom.regex']);
assert.equal(cfg.nix.enabled,true);
assert.equal(cfg.customManagers.length,1);
const files = {npm:[{managerData:{pnpmLockFile:'pnpm-lock.yaml'}},{managerData:{yarnLock:'yarn.lock'}},{}]};
eco.select(files,{Ecosystems:['pnpm']});
assert.equal(files.npm.length,1);
assert.ok(files.npm[0].managerData.pnpmLockFile);
const flake = hash=>JSON.stringify({root:'root',nodes:{root:{inputs:{test:'test',alias:['test']}},test:{locked:{narHash:hash}}}});
const first=flake('sha256-first'), next=flake('sha256-next');
const lock='version = 5\n\n[runtimes."."]\ntype = "nix"\ndigest = "'+eco.runtimeDigest(first)+'"\nlockfile = "flake.lock"\n\n[other]\nkey = "keep"\n';
const source={tree:[{path:'flake.lock'},{path:'cuenv.lock'}],read:()=>[lock,first]};
const branch={updatedArtifacts:[{type:'addition',path:'flake.lock',contents:next}]};
eco.syncRuntime(branch,source);
assert.equal(branch.updatedArtifacts[1].contents,lock.replace(eco.runtimeDigest(first),eco.runtimeDigest(next)));
assert.throws(()=>eco.syncRuntime(branch,{...source,read:()=>[lock,next]}));
assert.throws(()=>eco.runtimeDigest(flake(null)));
const target=JSON.parse(fs.readFileSync('/run/upkeep/target.json'));
for (const manager of cfg.enabledManagers) {
  const b={updatedArtifacts:[],upgrades:[{manager,updateType:'patch'}]};
  prepare(b,target);
  assert.ok(b.commitMessage,manager);
}
const run=(cmd,...args)=>execFileSync(cmd,args,{encoding:'utf8',timeout:30000});
process.chdir('/tmp');
fs.mkdirSync('fixtures');
process.chdir('fixtures');
const inputs={
 'requirements.txt':'requests==2.32.3',
 'pyproject.toml':'[project]\nname="app"\nversion="1.0.0"\ndependencies=["requests==2.32.3"]\n',
 'main.tf':'terraform {\n required_providers {\n hcloud = {\n source = "hetznercloud/hcloud"\n version = "1.50.0"\n }\n }\n}\n',
 'compose.yaml':'services:\n  web:\n    image: nginx:1.26.0\n',
 'Chart.yaml':'apiVersion: v2\nname: demo\nversion: 1.0.0\ndependencies:\n  - name: redis\n    version: 18.0.0\n    repository: https://charts.bitnami.com/bitnami\n',
 'values.yaml':'image:\n  repository: nginx\n  tag: 1.26.0\n',
 'cue.mod/module.cue':'module: "example.com/demo@v0"\ndeps: "github.com/cuenv/cuenv@v0": v: "v0.91.0"\n',
 'flake.nix':'{ inputs.demo.url = "github:example/demo"; }',
 'flake.lock':JSON.stringify({version:7,root:'root',nodes:{root:{inputs:{demo:'demo'}},demo:{locked:{type:'github',owner:'example',repo:'demo',rev:'a'.repeat(40),narHash:'sha256-test'},original:{type:'github',owner:'example',repo:'demo'}}}}),
};
inputs['infra.tofu']=inputs['main.tf'].replaceAll('hcloud','cloud').replaceAll('hetznercloud/cloud','example/cloud');
fs.mkdirSync('cue.mod');
for (const [file,text] of Object.entries(inputs)) fs.writeFileSync(file,text);
const output=execFileSync('renovate',[],{encoding:'utf8',timeout:45000,maxBuffer:8<<20,
  env:{PATH:process.env.PATH,HOME:'/tmp',LOG_FORMAT:'json',LOG_LEVEL:'debug',RENOVATE_CONFIG_FILE:'/opt/upkeep/config.js'}});
const inventory=output.trim().split('\n').map(l=>JSON.parse(l)).find(e=>e.msg==='Extracted dependencies').packageFiles;
for (const name of ['pip_requirements','poetry','terraform','docker-compose','helmv3','helm-values','regex','nix']) {
  assert.ok(inventory[name]?.[0].deps.length, name+' missing from '+Object.keys(inventory));
}
assert.ok(inventory.terraform.some(f=>f.packageFile==='infra.tofu' && f.deps.length));
assert.equal(inventory.regex[0].deps[0].depName,'cuenv/cuenv');
fs.writeFileSync('pyproject.toml',inputs['pyproject.toml'].replace('"requests==2.32.3"',''));
run('uv','lock','--offline','--no-python-downloads');
run('poetry','lock');
fs.writeFileSync('package.json','{"name":"demo","version":"1.0.0"}');
run('pnpm','install','--offline','--lockfile-only','--ignore-scripts');
run('yarn','install','--offline','--ignore-scripts');
for (const file of ['pnpm-lock.yaml','yarn.lock','poetry.lock','uv.lock']) assert.ok(fs.statSync(file).size);
// Exercise the real read-only Nix store wrapper and Helm lock generation
// twice. The fixture dependencies are local, with no external registry.
fs.mkdirSync('/tmp/lock-test');
process.chdir('/tmp/lock-test');
fs.mkdirSync('/tmp/local-input');
fs.mkdirSync('chart');
fs.mkdirSync('local-chart');
fs.writeFileSync('flake.nix','{ inputs.demo.url = "path:/tmp/local-input"; outputs = _: {}; }');
const locks=[];
for (const v of ['1.0.0','1.1.0']) {
  fs.writeFileSync('/tmp/local-input/flake.nix','{ outputs = _: {}; } # '+v);
  run('nix','--offline','--extra-experimental-features','nix-command flakes','flake','update','demo');
  const hash=JSON.parse(fs.readFileSync('flake.lock')).nodes.demo.locked.narHash;
  assert.match(hash,/^sha256-/);
  locks.push(hash);
  fs.writeFileSync('local-chart/Chart.yaml','apiVersion: v2\nname: local\nversion: '+v+'\n');
  fs.writeFileSync('chart/Chart.yaml','apiVersion: v2\nname: app\nversion: 1.0.0\ndependencies:\n  - name: local\n    version: '+v+'\n    repository: file://../local-chart\n');
  run('helm','dependency','update','--skip-refresh','chart');
  assert.ok(fs.readFileSync('chart/Chart.lock','utf8').includes('version: '+v));
}
assert.notEqual(locks[0],locks[1]);
const {refresh}=require('/opt/upkeep/hashes.js');
const pin='foo==1.0.0', old='a'.repeat(64), fresh='b'.repeat(64);
const hashed=pin+' --hash=sha256:'+old+'\nother==1.0\n';
const version={info:{name:'foo',version:'1.0.0'},urls:[{digests:{sha256:fresh}},{yanked:true,digests:{sha256:old}}]};
assert.equal(refresh(hashed,pin,version),hashed.replace(old,fresh).replace(' --hash',' '+String.fromCharCode(92)+'\n    --hash'));
assert.throws(()=>refresh(hashed,pin,{...version,urls:[]}));
assert.throws(()=>refresh(hashed+hashed,pin,version));
