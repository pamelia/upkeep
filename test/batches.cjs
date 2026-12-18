const assert = require('node:assert/strict');
const {id,partition,resolve} = require('/opt/upkeep/batches.js');

function update(depName) {
  return {depName,manager:'npm',packageFile:'package.json',currentValue:'1.0.0',newVersion:'2.0.0',branchName:'batch'};
}
const items=['a','b','c','d','e','f'].map(update);
const groups=[['a','b'],['b','c']];
const failed=new Set([id(items)]);
partition(items,groups,failed);
const first = Map.groupBy(items,u=>u.branchName);
assert.equal(first.size,2);
assert.equal(items[0].branchName,items[2].branchName);
for (const part of first.values()) failed.add(id(part));
partition(items,groups,failed);
assert.equal(new Set(items.map(u=>u.branchName)).size,4);
const again=items.map(u=>update(u.depName)).reverse();
partition(again,groups,failed);
assert.deepEqual(again.reverse(),items);
const changed=items.map(u=>update(u.depName));
changed[0].newVersion='2.1.0';
partition(changed,groups,failed);
assert.ok(changed.every(u=>u.branchName==='batch'));

async function testPeers() {
  const pkg = {version:'1.0.0',resolved:'https://registry.npmjs.org/c',peerDependencies:{b:'^1'}};
  const read=async()=>JSON.stringify({packages:{'node_modules/c':pkg}});
  const pair=['b','c'].map(update);
  const linked=await resolve(pair,read,async()=>({version:'2.0.0',peerDependencies:{b:'^2'}}));
  partition(pair,linked,new Set([id(pair)]));
  assert.deepEqual(pair.map(u=>u.branchName),['batch','batch']);
  await resolve(pair,read,async()=>{throw Error('offline')});
  assert.deepEqual(pair.map(u=>u.depName),['c']);
  const chain=['b','c'].map(update);
  await resolve(chain,async()=>JSON.stringify({packages:{'node_modules/c':pkg,
    'node_modules/d':{...pkg,peerDependencies:{c:'^1'}}}}),async()=>({version:'2.0.0'}));
  assert.deepEqual(chain,[]);
}
testPeers().catch(err=>{console.error(err);process.exitCode=1;});
