// The proposal worker has credentials. Only the dedicated runner may load CUE
// or execute repository code. Its entire response is a fixed status word.
const {execFileSync} = require('node:child_process');

const socket = '/run/cuenv/preflight.sock';
const limit = 40 << 20;
const encode = data => Buffer.from(data).toString('base64');

function check(source, changes) {
  if (process.env.UPKEEP_CUENV_PREFLIGHT !== 'true' || !changes.length) return 'skip';
  try {
    const tree = source.tree;
    if (!tree.some(f => f.path === 'env.cue')) return 'skip';
    if (tree.length > 5000) return 'retry';
    // checkout.read accepts only regular Git blobs and bounds their total size.
    const contents = source.read(tree);
    const files = tree.map((f,i) => [f.path, f.mode, encode(contents[i])]);
    const final = new Map(changes.map(f => [f.path, f]));
    const edits = [...final.values()].map(f => [f.path, f.type === 'deletion' ? null : encode(f.contents)]);
    const input = JSON.stringify({files, edits});
    if (Buffer.byteLength(input) > limit) return 'retry';
    const result = execFileSync('/usr/bin/curl', [
      '-q', '--fail', '--silent', '--max-time', '100', '--unix-socket', socket,
      '--data-binary', '@-', 'http://localhost/check',
    ], {input, env:{}, timeout:105000, maxBuffer:64, stdio:['pipe','pipe','ignore']}).toString();
    if (['skip','ready','failed'].includes(result)) return result;
  } catch { /* Missing runner, unsupported snapshot or timeout. */ }
  return 'retry';
}

module.exports = {check, socket, limit};
