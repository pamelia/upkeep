const assert = require('node:assert/strict');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const old = 'a'.repeat(64), fresh = 'b'.repeat(64);
const pin = 'anyio==4.17.0';
if (require.main !== module) {
  global.fetch = async url => {
    assert.equal(url, 'https://pypi.org/pypi/anyio/4.17.0/json');
    return {ok: true, json: async () => ({
      info: {name: 'anyio', version: '4.17.0'},
      urls: [{digests: {sha256: fresh}}],
    })};
  };
} else {
  const dir = fs.mkdtempSync('/tmp/upkeep-hashes-');
  try {
    const file = 'requirements.txt';
    const input = pin + ' ' + String.fromCharCode(92) + '\n    --hash=sha256:' + old +
      '\nother==1.0 --hash=sha256:' + old + '\n';
    fs.writeFileSync(dir + '/' + file, input);
    execFileSync('hashin', [pin, '-r', file], {
      cwd: dir, env: {PATH: process.env.PATH, NODE_OPTIONS: '--require=' + __filename},
    });
    assert.equal(fs.readFileSync(dir + '/' + file, 'utf8'), input.replace(old, fresh));
  } finally {
    fs.rmSync(dir, {recursive: true, force: true});
  }
}
