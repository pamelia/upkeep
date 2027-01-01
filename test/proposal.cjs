// Exercise the actual Renovate binary with a loopback GitHub and npm fixture.
// Run only in the isolated container created by check.sh.
const assert = require('node:assert/strict');
const {execFile, execFileSync} = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const {promisify} = require('node:util');

function git(...args) {
  return execFileSync('git', args).toString().trim();
}
process.chdir('/tmp');
git('init', '-q', '-b', 'main', 'source');
process.chdir('/tmp/source');
git('config', '--global', 'user.name', 'Fixture');
git('config', '--global', 'user.email', 'fixture@example.org');
const python = process.env.FIXTURE === 'python';
const bun = process.env.FIXTURE === 'bun';
const held = process.env.FIXTURE === 'go-held';
const cuenv = process.env.FIXTURE.startsWith('cuenv-');
const go = held || cuenv || process.env.FIXTURE === 'go';
if (cuenv) {
  fs.mkdirSync('cue.mod');
  fs.writeFileSync('cue.mod/module.cue','module: "example.com/fixture@v0"\nlanguage: version: "v0.18.0"\n');
  const expected = process.env.FIXTURE === 'cuenv-pass' ? '1.27.5' : '1.27.4';
  fs.writeFileSync('env.cue',`package cuenv
name: "fixture"
tasks: preflight: {
  inputs: ["go.mod"]
  command: "grep"
  args: ["-F", "go ${expected}", "go.mod"]
  hermetic: false
}
`);
  git('add', 'env.cue', 'cue.mod');
}
const refresh = process.env.FIXTURE === 'refresh';
const freshBlocked = process.env.FIXTURE === 'fresh-blocked';
const blocked = freshBlocked || process.env.FIXTURE === 'blocked';
const split = process.env.FIXTURE === 'split';
const security = ['cooldown','expedite'].includes(process.env.FIXTURE);
const batch = split || security || ['per-manifest','all','batch-preview'].includes(process.env.FIXTURE);
const all = process.env.FIXTURE === 'all';
const original = {name: 'service', version: '1.0.0', dependencies: {'test-dep': '1.0.0'}};
if (batch) original.dependencies['another-dep']='1.0.0';
if (go || all) {
  fs.writeFileSync('go.mod', 'module example.org/service\n\ngo 1.27.4\n');
  fs.writeFileSync('service.go', 'package service\n');
  git('add', 'go.mod', 'service.go');
}
if (bun) {
  fs.writeFileSync('package.json', JSON.stringify(original));
  fs.writeFileSync('bun.lock', JSON.stringify({
    lockfileVersion:1, workspaces:{'':{name:original.name,dependencies:original.dependencies}},
    packages:{'test-dep':['test-dep@1.0.0','',{},'sha512-AAAA']},
  }));
  fs.writeFileSync('bun.nix', '# initial');
  fs.writeFileSync('.npmrc','registry=http://127.0.0.1:8899/npm/\n');
  git('add','package.json','bun.lock','bun.nix','.npmrc');
} else if (python) {
  fs.mkdirSync('quant');
  fs.writeFileSync('quant/requirements.in','AnyIO == 4.16.0  # keep\r\n');
  fs.writeFileSync('quant/requirements.txt','anyio==4.16.0 \\\n    --hash=sha256:'+'a'.repeat(64)+'\n');
  git('add','quant');
} else if (!go) {
  fs.writeFileSync('package.json', JSON.stringify(original));
  fs.writeFileSync('package-lock.json', JSON.stringify({
    name: original.name, version: original.version, lockfileVersion: 3, requires: true,
    packages: {
      '': original,
      ...(batch ? {'node_modules/another-dep': {version:'1.0.0',resolved:'http://127.0.0.1:8899/npm/another-dep/-/another-dep-1.0.0.tgz'}} : {}),
      'node_modules/test-dep': {version: '1.0.0', resolved: 'http://127.0.0.1:8899/npm/test-dep/-/test-dep-1.0.0.tgz'},
    },
  }));
  git('add', 'package.json', 'package-lock.json');
}
git('commit', '-qm', 'chore: seed repository');
fs.mkdirSync('/tmp/example');
git('clone', '-q', '--bare', '.', '/tmp/example/service.git');
process.chdir('/tmp/example/service.git');
git('config', 'http.receivepack', 'true');
const sha = git('rev-parse', 'main');
const expectedBatches=new Map();
if (split || security) {
  fs.writeFileSync('/run/upkeep/token','ghs_localfixture');
  fs.writeFileSync('/run/upkeep/target.json',JSON.stringify({Repository:'example/service',Branch:'main',
    Mode:'ci',Propose:true,Ecosystems:['npm'],Merge:{Enabled:true},SplitFailedBatches:true,
    Security:security ? {MinimumAgeHours:72,ExpediteAlerts:true} : undefined}));
  if (security) fs.writeFileSync('/run/upkeep/fixes.json',JSON.stringify(process.env.FIXTURE==='expedite' ?
    [{Ecosystem:'npm',Name:'test-dep',Manifest:'package-lock.json',Version:'1.0.2'}] : []));
  const items = [['test-dep','1.0.2','patch'],['another-dep','1.1.0','minor']].map(([depName,newValue,updateType])=>
    ({manager:'npm',packageFile:'package.json',currentValue:'1.0.0',depName,newValue,newVersion:newValue,updateType}));
  const {id}=require('/opt/upkeep/batches.js');
  const expected=split ? items.map(u=>[u]) : [process.env.FIXTURE==='cooldown' ? items.slice(1) : items];
  for (const group of expected) expectedBatches.set(id(group),group.map(u=>u.depName).sort());
  fs.writeFileSync('/run/upkeep/failed.json',JSON.stringify(split ? {[id(items)]:sha} : {}));
}
const viewer = {login: 'unit[bot]', databaseId: 42};
const repository = {
  id: 'fixture', nameWithOwner: 'example/service',
  defaultBranchRef: {name: 'main', target: {oid: sha}},
  isFork: false, isArchived: false, autoMergeAllowed: false,
  hasIssuesEnabled: false, hasVulnerabilityAlertsEnabled: false,
  squashMergeAllowed: true, issues: {nodes: []},
  pullRequests: {nodes: [], pageInfo: {hasNextPage: false}},
};
const registry = 'http://127.0.0.1:8899/npm/';
const old = '2024-01-03T00:00:00Z';
const latest = '1.0.2';
const versions = ['1.0.0', '1.0.1', latest];
// Force npm to read the package archive while generating the lockfile.
const bundled = {name: 'test-dep', version: latest, dependencies: {nested: '1.0.0'}, bundleDependencies: ['nested']};
let archiveReads = 0;
const pulls = [];
const writes = [];
const forbidden = [];

function transport(req, res, url, input) {
  const output = execFileSync('git', ['http-backend'], {input, env: {
    ...process.env, GIT_PROJECT_ROOT: '/tmp', GIT_HTTP_EXPORT_ALL: '1',
    PATH_INFO: url.pathname, QUERY_STRING: url.search.slice(1), REMOTE_USER: 'unit',
    REQUEST_METHOD: req.method, CONTENT_TYPE: req.headers['content-type'] || '',
    CONTENT_LENGTH: String(input.length),
  }});
  const end = output.indexOf('\r\n\r\n');
  for (const header of output.subarray(0, end).toString().split('\r\n')) {
    const [key, ...value] = header.split(': ');
    res.setHeader(key, value.join(': '));
  }
  res.end(output.subarray(end + 4));
}

const server = http.createServer(async (req, res) => {
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  const input = Buffer.concat(chunks);
  const url = new URL(req.url, registry);
  const path = url.pathname.replace('/api/v3', '').replace('/repos/example/service', '');
  if (req.method === 'POST' && !path.endsWith('/graphql') && !path.endsWith('/git-upload-pack')) {
    writes.push(path);
  }
  if (path.startsWith('/example/service.git/')) return transport(req, res, url, input);
  const body = input.length ? JSON.parse(input) : {};
  function respond(value, code = 200) {
    res.writeHead(code, {'Content-Type': 'application/json', 'x-github-enterprise-version': '3.19.0'});
    res.end(JSON.stringify(value));
  }
  if (path.endsWith('/graphql')) return respond({data: {viewer, repository}});
  if (path === '/meta' || path === '/') return respond({installed_version: '3.19.0'});
  if (path === '/pypi/anyio/json') {
    return respond({info:{name:'anyio'}, releases:{'4.16.0':[{upload_time:old}],'4.17.0':[{upload_time:old}]}});
  }
  if (path === '/go/releases') {
    return respond([{version: 'go1.27.5', stable: true}, {version: 'go1.27.4', stable: true}]);
  }
  if (path === `/npm/test-dep/-/test-dep-${latest}.tgz`) {
    archiveReads++;
    if (blocked) return respond({message:'fixture artifact unavailable'},404);
    fs.mkdirSync('/tmp/package/node_modules/nested', {recursive: true});
    fs.writeFileSync('/tmp/package/package.json', JSON.stringify(bundled));
    fs.writeFileSync('/tmp/package/node_modules/nested/package.json', JSON.stringify({name: 'nested', version: '1.0.0'}));
    res.writeHead(200, {'Content-Type': 'application/octet-stream'});
    return res.end(execFileSync('tar', ['-czf', '-', '-C', '/tmp', 'package']));
  }
  if (path === '/npm/another-dep') {
    const name='another-dep';
    return respond({name, 'dist-tags':{latest:'1.1.0'},
      versions:Object.fromEntries(['1.0.0','1.1.0'].map(version=>[version,{name,version,
        dist:{tarball:registry+name+'/-/'+name+'-'+version+'.tgz'}}])),
      time:{'1.0.0':old,'1.1.0':old}});
  }
  if (path === '/npm/test-dep') {
    return respond({
      name: 'test-dep', 'dist-tags': {latest},
      versions: Object.fromEntries(versions.map(version => [version, {
        ...(!bun && version === bundled.version ? bundled : {name: 'test-dep', version}),
        dist: {tarball: `${registry}test-dep/-/test-dep-${version}.tgz`},
      }])),
      time: {'1.0.0': old, '1.0.1': old, [latest]: process.env.FIXTURE === 'blocked' ? old : new Date().toISOString()},
    });
  }
  // The actual Git transport has already pushed the candidate to a temporary
  // ref. Reuse its tree and SHA in place of GitHub's signed commit.
  if (path === '/git/trees' || path === '/git/commits') {
    const commit = git('rev-list', '--all', '--not', 'main',
      ...pulls.map(p=>p.head.split(':')[1])).split('\n')[0];
    const tree = git('rev-parse', commit + '^{tree}');
    if (path === '/git/trees') return respond({sha: tree}, 201);
    assert.deepEqual(body.parents, [sha]);
    assert.equal(body.tree, tree);
    if (split || security) {
      const match = /^chore\(deps\): update dependencies\n\nDependency policy abcdef\nBatch ([a-f0-9]{64})$/.exec(body.message.trim());
      assert.ok(match,'missing signed batch identity');
      const deps=JSON.parse(git('show',commit+':package.json')).dependencies;
      const names=Object.keys(deps).filter(k=>deps[k]!==original.dependencies[k]).sort();
      assert.deepEqual(names,expectedBatches.get(match[1]));
      expectedBatches.delete(match[1]);
    }
    if (bun) assert.match(body.message.trim(), /^chore\(deps\): update dependencies\n\nDependency policy [a-f0-9]{64}$/);
    if (process.env.FIXTURE === 'github') assert.equal(body.message.trim(), 'chore(deps): update dependencies\n\nDependency policy abcdef');
    return respond({sha: commit}, 201);
  }
  if (path.startsWith('/git/commits/')) return respond({sha: path.split('/').pop()});
  if (path === '/git/refs' && req.method === 'POST') {
    assert.match(body.ref, /^refs\/heads\/mp\/upkeep\//);
    git('update-ref', body.ref, body.sha);
    return respond(body, 201);
  }
  if (path === '/pulls' && req.method === 'POST') {
    pulls.push(body);
    const ref = body.head.split(':')[1];
    return respond({
      ...body, user: viewer, head: {ref, sha: git('rev-parse', ref), repo: {full_name: repository.nameWithOwner}},
      base: {ref: 'main', sha}, state: 'open', number: 1, node_id: '1', labels: [],
      created_at: old, updated_at: old, html_url: 'http://127.0.0.1:8899/example/service/pull/1',
    }, 201);
  }
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    forbidden.push([req.method, path]);
    return respond({message: 'Resource not accessible by integration'}, 403);
  }
  if (path.includes('/matching-refs/') || path === '/pulls' || path.endsWith('/statuses')) return respond([]);
  return respond({message: 'Not Found'}, 404);
});

server.listen(8899, '127.0.0.1', async () => {
  try {
    if (held) {
      // Seed a previous worker's verified failure. The original PR can be
      // closed and main can have unrelated commits by the next hourly run.
      const q = require('/opt/upkeep/queue.js');
      const p = require('/opt/upkeep/preflight.js');
      const db=q.store('/decisions/upkeep.db');
      const tree=['go.mod','service.go'].map(path=>({path,type:'blob',sha:git('rev-parse',sha+':'+path)}));
      const parent='d'.repeat(40);
      const commit={sha:'f'.repeat(40),parents:[{sha:parent}],files:[
        {filename:'go.mod',sha:p.blob('module example.org/service\n\ngo 1.27.5\n')}]};
      await p.failed(db,async()=>({tree,truncated:false}),'',commit,parent);
      db.close();
    }
    fs.writeFileSync('/tmp/config.js', `
      const config = require('/opt/upkeep/${bun ? 'fixture-base' : 'propose'}.js');
      config.customDatasources.goReleases.defaultRegistryUrlTemplate = 'http://127.0.0.1:8899/go/releases';
      module.exports = {...config, endpoint: 'http://127.0.0.1:8899/api/v3/',
        internalHostAccess: 'allow', npmrc: 'registry=${registry}',
        ...(${python} && {customEnvVariables:{NODE_OPTIONS:'--require=/hashin.cjs'}}),
        packageRules: [...config.packageRules, {matchDatasources:['npm'], registryUrls:['${registry}']},
          {matchDatasources:['pypi'],registryUrls:['http://127.0.0.1:8899/pypi/']}],
      };`);
    const preview = process.env.UPKEEP_PROPOSE !== 'true';
    const [command,args] = bun ? ['upkeep',['github','worker']] :
      preview ? ['upkeep',['preview']] : ['renovate',[]];
    const {stdout} = await promisify(execFile)(command, args, {timeout: 45000, env: {
      ...process.env, UPKEEP_CONTINUOUS: String(blocked || refresh || go || python),
      UPKEEP_BATCH_MODE: batch ? (all ? 'all' : 'per-manifest') : 'individual',
      ...(refresh ? {UPKEEP_QUEUE:'apply', UPKEEP_REFRESH_BRANCH:'mp/upkeep/test-dep-1.x',
        UPKEEP_REFRESH_HEAD:sha, UPKEEP_REFRESH_PR:'7', UPKEEP_REFRESH_PATHS:'["package.json","package-lock.json"]'} : {}), RENOVATE_CONFIG_FILE: '/tmp/config.js',
    }});
    assert.deepEqual(forbidden, []);
    assert.equal(git('rev-parse', 'main'), sha);
    if (cuenv) {
      const decisions = fs.readFileSync('/tmp/decisions.jsonl','utf8');
      if (process.env.FIXTURE === 'cuenv-pass') {
        assert.match(decisions,/cuenv preflight passed/);
      } else {
        assert.match(decisions,process.env.FIXTURE === 'cuenv-unavailable' ?
          /cuenv preflight unavailable/ : /cuenv preflight failed/);
        assert.deepEqual(pulls, []);
        assert.deepEqual(writes, []);
        assert.equal(git('rev-list','--all','--not','main'), '');
        if (preview) {
          const [plan, summary] = stdout.trim().split('\n').map(line => JSON.parse(line));
          assert.equal(plan.reason,'cuenv-failed');
          assert.equal(summary.blocked,1);
          assert.equal(summary.wouldPropose,0);
        }
        console.log('Held fixture proposal before publication:', process.env.FIXTURE);
        return;
      }
    }
    if (process.env.UPKEEP_PROPOSE !== 'true') {
      assert.deepEqual(writes, []);
      const [plan, summary] = stdout.trim().split('\n').map(line => JSON.parse(line));
      assert.equal(plan.status, 'would-propose');
      assert.equal(plan.ci, 'not-run');
      assert.deepEqual(plan.files, ['package-lock.json', 'package.json']);
      if (batch) {
        assert.deepEqual(plan.updates.map(u=>u.package).sort(),['another-dep','test-dep']);
        assert.equal(plan.branch,'mp/upkeep/batch/package.json/non-major');
      } else assert.equal(plan.updates[0].to, latest);
      assert.equal(summary.wouldPropose, 1);
      assert.equal(summary.blocked, 0);
      assert.deepEqual(pulls, []);
      console.log('Read-only rehearsal made no Git or API writes');
      return;
    }
    if (refresh) {
      assert.deepEqual(pulls, []);
      assert.deepEqual(writes, []);
      assert.equal(git('rev-list','--all','--not','main'), '');
      console.log('Missing refresh target cannot create a PR or branch');
      return;
    }
    if (held) {
      assert.deepEqual(pulls, []);
      assert.deepEqual(writes, []);
      assert.equal(git('rev-list','--all','--not','main'), '');
      console.log('Replayed a failed proposal without Git or API writes');
      return;
    }
    if (blocked) {
      assert.ok(archiveReads > 0);
      assert.deepEqual(pulls, []);
      assert.deepEqual(writes, []);
      assert.equal(git('rev-list','--all','--not','main'), '');
      if (freshBlocked) {
        assert.match(stdout, /"result": "done"/);
        assert.ok(!fs.existsSync('/tmp/decisions.jsonl'));
      } else assert.match(fs.readFileSync('/tmp/decisions.jsonl','utf8'), /lockfile/);
      console.log('Blocked broken artifact before Git and PR writes');
      return;
    }
    if (split || security) assert.equal(expectedBatches.size,0,'missing expected signed update');
    if (security) {
      assert.equal(pulls.length,1);
      const ref=pulls[0].head.split(':')[1];
      const lock=JSON.parse(git('show',ref+':package-lock.json')).packages;
      assert.equal(lock['node_modules/another-dep'].version,'1.1.0');
      assert.equal(lock['node_modules/test-dep'].version,process.env.FIXTURE==='cooldown'?'1.0.0':latest);
      return;
    }
    if (split) {
      assert.equal(pulls.length,2,JSON.stringify(pulls.map(p=>p.head)));
      const upgraded = pulls.map(pr=>{
        const ref=pr.head.split(':')[1];
        assert.match(ref,/^mp\/upkeep\/split-[0-9a-f]{24}$/);
        const deps=JSON.parse(git('show',ref+':package.json')).dependencies;
        const lock=JSON.parse(git('show',ref+':package-lock.json')).packages;
        for (const [name,v] of Object.entries(deps)) assert.equal(lock['node_modules/'+name].version,v);
        return Object.keys(deps).filter(k=>deps[k]!=='1.0.0');
      });
      assert.deepEqual(upgraded.sort(),[['another-dep'],['test-dep']]);
      return;
    }
    assert.equal(pulls.length, 1);
    const [pr] = pulls;
    assert.equal(pr.base, 'main');
    assert.match(pr.head, /^example:mp\/upkeep\//);
    if (python) {
      const ref=pr.head.split(':')[1];
      assert.equal(git('show',ref+':quant/requirements.in'),'AnyIO == 4.17.0  # keep');
      assert.equal(git('show',ref+':quant/requirements.txt'),'anyio==4.17.0 \\\n    --hash=sha256:'+'b'.repeat(64));
      return;
    }
    if (go) {
      assert.match(pr.title, /^chore\(deps\): .*1\.27\.5/);
      assert.match(git('show', pr.head.split(':')[1] + ':go.mod'), /^go 1\.27\.5$/m);
      console.log('Created a fixture PR from stable Go releases without timestamps');
      return;
    }
    if (batch) {
      const ref=pr.head.split(':')[1];
      assert.equal(ref,all?'mp/upkeep/all-dependencies':'mp/upkeep/batch/package.json/non-major');
      if (all) assert.match(git('show',ref+':go.mod'),/^go 1\.27\.5$/m);
      assert.equal(JSON.parse(git('show',ref+':package.json')).dependencies['another-dep'],'1.1.0');
      assert.equal(JSON.parse(git('show',ref+':package-lock.json')).packages['node_modules/another-dep'].version,'1.1.0');
    } else assert.match(pr.title, /^chore\(deps\): .*1\.0\.2/);
    const changed = JSON.parse(git('show', pr.head.split(':')[1] + ':package.json'));
    assert.equal(changed.dependencies['test-dep'], latest);
    if (bun) {
      const ref=pr.head.split(':')[1];
      assert.match(git('show',ref+':bun.lock'), /test-dep@1\.0\.2/);
      assert.match(git('show',ref+':bun.nix'), /test-dep/);
      return;
    }
    const lock = JSON.parse(git('show', pr.head.split(':')[1] + ':package-lock.json'));
    assert.equal(lock.packages[''].dependencies['test-dep'], latest);
    assert.equal(lock.packages['node_modules/test-dep'].version, latest);
    assert.ok(archiveReads > 0);
    assert.equal(lock.packages['node_modules/test-dep/node_modules/nested'].version, '1.0.0');
    console.log('Created a fixture PR with a matching npm lockfile including a bundled dependency');
  } finally {
    server.close();
  }
});
