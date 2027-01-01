const assert = require('node:assert/strict');
const fs = require('node:fs');
const d = require('/opt/upkeep/decisions.js');
const pkg={name:'app',version:'1.0.0',dependencies:{lib:'1.0.0'}};
const lock={lockfileVersion:3,packages:{'':pkg,'node_modules/lib':{version:'1.0.0',resolved:'https://registry.npmjs.org/lib/-/lib-1.0.0.tgz'}}};
const consumer={version:'1.2.3',resolved:'https://registry.npmjs.org/plugin/-/plugin-1.2.3.tgz',peerDependencies:{lib:'^1'}};
const installed={'node_modules/plugin':consumer};
const candidates=new Map([['plugin',{newVersion:'1.3.0'}]]);
async function test(){
  assert.ok(d.validate(JSON.stringify(pkg),JSON.stringify(lock)));
  assert.ok(!d.validate(JSON.stringify({...pkg,dependencies:{lib:'2.0.0'}}),JSON.stringify(lock)));
  assert.ok(!d.permit({updatedPackageFiles:[],updatedArtifacts:[],artifactErrors:[{}]}));
  assert.deepEqual(await d.peers(installed,'lib','2.0.0',candidates,async()=>({version:'1.3.0',peerDependencies:{lib:'^1 || ^2'}})),{group:['plugin']});
  assert.match((await d.peers(installed,'lib','2.0.0',new Map())).blocked,/requires lib/);
  assert.ok(d.wheel('lib-1.0-cp314-cp314-manylinux_2_28_x86_64.whl',14));
  assert.ok(!d.wheel('lib-1.0-cp314-cp314-manylinux_2_28_x86_64.whl',15));
  assert.ok(!d.wheel('lib-1.0-cp314-cp314-manylinux_2_28_aarch64.whl',14));
  assert.ok(d.wheel('lib-1.0-cp38-abi3-manylinux2014_x86_64.whl',15));
  assert.ok(d.wheel('lib-1.0-py3-none-any.whl',15));
  const digest='a'.repeat(64);
  const path='app/requirements.txt', input='app/requirements.in';
  const base='some-pkg==1.0 --hash=sha256:'+digest+'\nother==1.0 --hash=sha256:'+digest;
  const artifact={type:'addition',path,contents:base.replaceAll('1.0','1.1').replaceAll(digest,'b'.repeat(64))};
  function sync(text,files=[]) {
    const source={tree:[{path},{path:input}],read:()=>[Buffer.from(base),Buffer.from(text)]};
    const branch={upgrades:[{manager:'pip_requirements',packageFile:path}],updatedPackageFiles:files,updatedArtifacts:[artifact]};
    d.syncPythonInputs(branch,source);
    return branch.updatedArtifacts.slice(1);
  }
  assert.deepEqual(sync('Some_Pkg==1.0 # direct\r\n'),[
    {type:'addition',path:input,contents:'Some_Pkg==1.1 # direct\r\n'}]);
  assert.deepEqual(sync('some-pkg==1.0',[{path:input}]),[]);
  assert.deepEqual(sync('some-pkg==0.9\nother>=1.0\nother==1.0; python_version < "3.13"'),[]);
  assert.throws(()=>sync('some-pkg==1.0\nSome_Pkg==1.0'),/duplicate Python input/);
  global.fetch=async()=>({ok:true,json:async()=>({urls:[{filename:'lib-1.0-cp314-cp314-manylinux_2_28_x86_64.whl',digests:{sha256:digest}}]})});
  const read=path=>path==='Dockerfile'?'RUN pip install --require-hashes --only-binary=:all: -r requirements.txt':'lib==1.0 --hash=sha256:'+digest;
  for(let i=0;i<2;i++) {
    d.open('/tmp/test.db');
    const dep={depName:'python',currentValue:'3.12-slim-bookworm',updates:[13,14,15].map(n=>({newValue:'3.'+n+'-slim-bookworm'}))};
    await d.pythonPlan({packageFile:'Dockerfile',deps:[dep]},read);
    assert.deepEqual(dep.updates,[{newValue:'3.14-slim-bookworm'}]);
    assert.equal(fs.readFileSync('/tmp/decisions.jsonl','utf8').trim().split('\n').length,2);
  }
  const queue=require('/opt/upkeep/queue.js');
  const db=queue.store('/tmp/test.db');
  const manifest=JSON.stringify(pkg);
  const pinned=JSON.stringify({packages:installed});
  for (let n=0;n<2;n++) {
    const dep={depName:'lib',currentValue:'1.0.0',updates:[{newValue:'2.0.0',newVersion:'2.0.0'}]};
    await d.npmPlan({}, {packageFile:'package.json',deps:[dep]},path=>path==='package.json'?manifest:pinned);
    assert.deepEqual(dep.updates,[]);
    const rows=db.prepare('SELECT * FROM blocked_inputs').all();
    assert(queue.waiting({file:'package.json',before:manifest,after:manifest.replace('"lib":"1.0.0"','"lib":"2.0.0"'),current:manifest},rows,pinned));
  }
  await d.npmPlan({}, {packageFile:'package.json',deps:[]},()=>null);
  assert.deepEqual(db.prepare('SELECT * FROM blocked_inputs').all(),[]);
  db.close();
  assert.equal(d.recent({id:'missing',fingerprint:'abc'}),undefined);
  console.log('Validated npm lockfiles, peer resolution, wheel fallback and SQLite deduplication');
}
test().catch(err=>{console.error(err);process.exitCode=1;});
