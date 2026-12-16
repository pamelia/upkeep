const assert = require('node:assert/strict');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const {checkout} = require('/opt/upkeep/preflight.js');
const {check} = require('/opt/upkeep/cuenv.js');

const root = fs.mkdtempSync('/tmp/fixture-');
const git = (...args) => execFileSync('git',args,{cwd:root}).toString().trim();
git('init','-q');
fs.mkdirSync(root+'/cue.mod');
fs.writeFileSync(root+'/cue.mod/module.cue','module: "example.com/fixture@v0"\nlanguage: version: "v0.18.0"\n');
fs.writeFileSync(root+'/manifest','old');
fs.writeFileSync(root+'/removed','delete me');
function snapshot(tasks) {
  if (tasks) fs.writeFileSync(root+'/env.cue','package cuenv\nname: "fixture"\ntasks: '+tasks+'\n');
  git('add','.');
  return checkout(root,git('write-tree'));
}
const changes = [{path:'manifest',contents:'partial'}, {path:'manifest',contents:'new'},
  {path:'lock',contents:'generated'}, {path:'removed',type:'deletion'}];
assert.equal(check(snapshot(),changes),'skip');
const source = snapshot(`{
  verify: {
    labels: ["preflight"]
    inputs: ["manifest"]
    command: "bash", args: ["verify"]
    hermetic: false
  }
  unrelated: {labels:["preflight"], inputs:["other"], command:"false"}
  deploy: {command:"false"}
}`);
delete process.env.UPKEEP_CUENV_PREFLIGHT;
assert.equal(check(source,changes),'skip');
process.env.UPKEEP_CUENV_PREFLIGHT='true';
fs.writeFileSync(root+'/verify',`#!/bin/bash
set -eu
# Model an extracted CUE module even when this test runs offline.
mkdir -p "$HOME/.cache/cue/mod/extract/example/schema"
touch "$HOME/.cache/cue/mod/extract/example/schema/task.cue"
chmod -R a-w "$HOME/.cache/cue/mod/extract"
ln -s /usr/bin "$HOME/cache-link"
test "$(cat manifest)" = new
test "$(cat lock)" = generated
test ! -e removed
test ! -e /run/upkeep/token
test ! -e /decisions
test ! -e untracked
if printenv UPKEEP_REPOSITORY; then exit 1; fi
echo private-task-output
`, {mode:0o755});
const verified = snapshot();
fs.writeFileSync(root+'/untracked','untracked');
assert.equal(check(verified,changes),'ready');
assert.equal(check(verified,changes.slice(0,1)),'failed');
assert.equal(check(verified,[{path:'docs',contents:'note'}]),'skip');
assert.equal(check(verified,[{path:'other',contents:'changed'}]),'failed');
assert.equal(check(verified,[{path:'../bad',contents:'unsafe'}]),'retry');
assert.equal(check(verified,[{path:'env.cue',contents:'unsafe'}]),'retry');
assert.equal(check(snapshot('{deploy:{command:"false"}}'),changes),'skip');
assert.equal(check(snapshot('{preflight:{command:"false",inputs:["lock"]}}'),changes),'failed');
assert.equal(check(snapshot('{preflight:{command:"false",hermetic:false,inputs:["removed"]}}'),changes),'failed');
assert.equal(check(snapshot('{bad'),changes),'retry');
fs.symlinkSync('/run/upkeep/token',root+'/unsafe');
assert.equal(check(snapshot('{preflight:{command:"true"}}'),changes),'retry');
assert.equal(fs.readFileSync(root+'/manifest','utf8'),'old');
console.log('Verified cuenv input selection, final artifacts, credential isolation and invalid snapshots');
