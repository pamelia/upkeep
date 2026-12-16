// Runs in a separate, per-repository container without the worker's token,
// checkout, decision database, Kubernetes credentials or promotion journal.
const fs = require('node:fs');
const http = require('node:http');
const {join, dirname} = require('node:path');
const {execFileSync} = require('node:child_process');
const {socket, limit} = require('./cuenv.js');

function cleanup(home) {
  // CUE extracts imported modules into read-only directories. Restore owner
  // write access to directories only, without traversing task-created links.
  execFileSync('/usr/bin/find', ['-P', home, '-type', 'd', '!', '-perm', '-u+w',
    '-execdir', '/usr/bin/chmod', 'u+w', '--', '{}', '+'],
    {env:{PATH:'/usr/bin:/bin'}, stdio:'ignore', timeout:5000});
  fs.rmSync(home,{recursive:true,force:true});
}

function validate({files, edits}) {
  const home = fs.mkdtempSync('/tmp/upkeep-cuenv-');
  const cwd = join(home, 'repo');
  const env = {
    HOME:home, PATH:'/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/bin:/bin',
    CI:'true', GIT_CONFIG_NOSYSTEM:'1', GIT_CONFIG_GLOBAL:'/dev/null',
    GIT_TERMINAL_PROMPT:'0', GOTOOLCHAIN:'local',
  };
  // GNU timeout also signals the task's process group. Never forward task
  // output to Renovate, the pod log or the decision journal.
  const run = (seconds, args, capture=false) => execFileSync('/usr/bin/timeout',
    ['--kill-after=2s', String(seconds), ...args],
    {cwd, env, maxBuffer:2<<20, stdio:['ignore',capture?'pipe':'ignore','ignore']});
  const git = (...args) => run(5,['git',...args]);
  const task = (...args) => ['/usr/local/bin/cuenv','task',...args];
  function write(path, data, mode) {
    if (path.split('/').some(part => !part || part==='.' || part==='..' || part.toLowerCase()==='.git')) {
      throw Error('unsafe snapshot path');
    }
    const dest = join(cwd,path);
    if (data === null) return fs.unlinkSync(dest);
    fs.mkdirSync(dirname(dest),{recursive:true});
    fs.writeFileSync(dest,Buffer.from(data,'base64'),{mode});
  }
  try {
    fs.mkdirSync(cwd);
    for (const [path,mode,data] of files) write(path,data,mode==='100755'?0o755:0o644);
    git('init','-q','-b','main');
    git('add','-f','--','.');
    git('-c','user.name=Upkeep','-c','user.email=fixture@example.invalid','commit','-qm','preflight base');
    // Discover the contract on the base, before applying the proposed files.
    const tasks = JSON.parse(run(15,task('--output','json'),true));
    if (!Array.isArray(tasks)) return 'retry';
    let selector;
    if (tasks.some(t => t.node.labels?.includes('preflight'))) selector = ['--label','preflight'];
    else if (tasks.some(t => t.name === 'preflight')) selector = ['preflight'];
    else return 'skip';
    for (const [path,data] of edits) {
      if (path.endsWith('.cue') || path.startsWith('cue.mod/') || path==='cuenv.lock') return 'retry';
      write(path,data,0o644);
    }
    // Include new lockfiles and deletions in the native affected-task diff.
    git('add','-f','-A','--','.');
    // CI without a recognised provider would otherwise select every task.
    const affected = task(...selector,'--affected','--from','HEAD');
    const plan = JSON.parse(run(10,[...affected,'--dry-run'],true));
    if (!Array.isArray(plan.tasks)) return 'retry';
    if (!plan.tasks.length) return 'skip';
    try { run(45,affected); }
    catch (err) { return [2,3].includes(err.status) ? 'failed' : 'retry'; }
    return 'ready';
  } finally { cleanup(home); }
}

function log(msg, fields) {
  console.log(JSON.stringify({time:new Date().toISOString(), level:'INFO', msg,
    component:'cuenv', repository:process.env.UPKEEP_REPOSITORY, ...fields}));
}

fs.rmSync(socket,{force:true});
http.createServer({requestTimeout:10000}, async (req,res) => {
  const start = performance.now();
  let status = 'retry';
  try {
    if (req.method !== 'POST' || req.url !== '/check' || !(Number(req.headers['content-length']) <= limit)) {
      res.writeHead(400).end();
      return;
    }
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    status = validate(JSON.parse(Buffer.concat(chunks)));
  } catch { /* Never log request data, task output or exception text. */ }
  log('preflight completed', {status, durationMs:Math.round(performance.now()-start)});
  res.end(status);
}).listen(socket, () => log('started'));
