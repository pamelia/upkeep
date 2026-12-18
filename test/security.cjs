const assert = require('node:assert/strict');
const {generateKeyPairSync,sign,createHash} = require('node:crypto');
const {allowed,verifyLocks} = require('/opt/upkeep/security.js');
const now=Date.now();
const update={manager:'npm',depName:'demo',packageFile:'package.json',newVersion:'1.0.2',releaseTimestamp:new Date(now-3600000).toISOString()};
const policy={MinimumAgeHours:24,ExpediteAlerts:true,PinDigests:true};
const fixes=[{Ecosystem:'npm',Name:'demo',Manifest:'package-lock.json',Version:'1.0.2'}];
assert.ok(allowed(update,policy,fixes,now));
assert.equal(update.prPriority,100);
assert.ok(!allowed(update,{...policy,DenyPackages:['demo']},fixes,now));
for (const change of [{newVersion:'1.0.3'},{packageFile:'sub/package.json'},{manager:'cargo'}]) {
  assert.ok(!allowed({...update,...change},policy,fixes,now));
}
assert.ok(!allowed(update,policy,[],now));
assert.ok(allowed(update,policy,[],now+24*3600000));
assert.ok(!allowed({...update,releaseTimestamp:null},policy,[],now));
assert.ok(!allowed({...update,manager:'github-actions'},policy,[],now+24*3600000));
assert.ok(allowed({...update,manager:'github-actions',newDigest:'a'.repeat(40)},policy,[],now+24*3600000));
assert.ok(!allowed({...update,datasource:'docker'},policy,fixes,now));
assert.ok(allowed({...update,datasource:'docker',newDigest:'sha256:'+'1'.repeat(64)},policy,fixes,now));
async function signatures() {
  const {publicKey,privateKey}=generateKeyPairSync('ec',{namedCurve:'prime256v1'});
  const keys=[publicKey.export({format:'der',type:'spki'}).toString('base64')];
  const pkg={version:'1.0.2',resolved:'https://registry.npmjs.org/demo/-/demo-1.0.2.tgz',
    integrity:'sha512-'+createHash('sha512').update('tar').digest('base64')};
  const sig=sign('sha256',Buffer.from('demo@1.0.2:'+pkg.integrity),privateKey).toString('base64');
  const data={name:'demo',version:pkg.version,dist:{integrity:pkg.integrity,tarball:pkg.resolved,signatures:[{sig}]}};
  const path='package-lock.json';
  const base=new Map([[path,{}]]);
  const run=(packages,lookup=async()=>data)=>verifyLocks({upgrades:[update],
    updatedArtifacts:[{path,contents:JSON.stringify({packages})}]},base,keys,lookup);
  const good={'node_modules/demo':pkg};
  assert.ok(await run(good));
  assert.ok(!await run({}));
  assert.ok(!await run({...good,'node_modules/other':pkg}));
  assert.ok(!await run({'node_modules/demo':{...pkg,resolved:'https://invalid.example/a'}}));
  assert.ok(!await run(good,async()=>({...data,dist:{...data.dist,signatures:[]}})));
  assert.ok(!await run(good,async()=>({...data,dist:{...data.dist,signatures:[{sig:'invalid'}]}})));
  assert.ok(!await run(good,async()=>({...data,dist:{...data.dist,integrity:'wrong'}})));
}
signatures().catch(err=>{console.error(err);process.exitCode=1;});
