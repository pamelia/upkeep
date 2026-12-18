// Runs inside the pinned Renovate branch writer, after lockfile generation.
// Never invoke a repository script or evaluate a project flake.
const ecosystems = require('./ecosystems.js');
const fs = require('node:fs');
const {execFileSync} = require('node:child_process');
const {tmpdir} = require('node:os');
const {join} = require('node:path');

function generate(lock) {
  const dir = fs.mkdtempSync(join(tmpdir(), 'bun2nix-'));
  try {
    fs.writeFileSync(join(dir, 'bun.lock'), lock);
    return execFileSync('bun2nix', [], {
      cwd: dir, env: {PATH: process.env.PATH}, timeout: 30000,
      encoding: 'utf8', maxBuffer: 8 << 20, stdio: ['ignore', 'pipe', 'ignore'],
    });
  } finally {
    fs.rmSync(dir, {recursive: true, force: true});
  }
}

function prepare(config, target = JSON.parse(fs.readFileSync('/run/upkeep/target.json', 'utf8'))) {
  if (config.artifactErrors?.length) throw Error('incomplete dependency artifacts');
  if (target.Ecosystems.includes('cuenv')) ecosystems.syncRuntime(config,ecosystems.source);
  if (target.BunNix) {
    const locks = config.updatedArtifacts.filter(f => /(^|\/)bun\.lockb?$/.test(f.path));
    if (locks.length) {
      if (locks.length !== 1 || locks[0].path !== 'bun.lock' || locks[0].type !== 'addition') {
        throw Error('bunNix requires a root text bun.lock');
      }
      const contents = generate(locks[0].contents);
      if (!contents.trim()) throw Error('empty bun.nix');
      config.updatedArtifacts.push({path:'bun.nix', type:'addition', contents});
    }
  }
  if (target.Mode !== 'ci' || !target.Merge.Enabled) return;
  const types = ['minor','patch','digest','pin','pinDigest'];
  if (target.Merge.AllowMajor) types.push('major');
  if (!config.upgrades?.length || !config.upgrades.every(u =>
    ecosystems.managers(target.Ecosystems).includes(u.manager === 'regex' ? 'custom.regex' : u.manager) && types.includes(u.updateType))) return;
  // The coordinator verifies this exact signed message, parent and changed paths.
  config.commitMessage = 'chore(deps): update dependencies\n\nDependency policy ' + process.env.UPKEEP_GITHUB_POLICY;
  if (target.SplitFailedBatches) config.commitMessage += '\nBatch '+require('./batches.js').id(config.upgrades);
  config.commitTrailers = [];
}
module.exports = {prepare};
