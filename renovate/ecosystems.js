const fs = require('node:fs');
const {createHash} = require('node:crypto');

const aliases = {
  python: ['pip_requirements','pep621','poetry'],
  helm: ['helmv3','helm-values'],
  compose: ['docker-compose'],
  pnpm: ['npm'], yarn: ['npm'],
  cue: ['custom.regex'], cuenv: ['custom.regex'],
  opentofu: ['terraform'],
};
const managers = names => [...new Set(names.flatMap(name => aliases[name] || [name]))];

const cueModules = {
  customType: 'regex',
  description: 'GitHub-backed CUE module versions',
  managerFilePatterns: ['/(^|\\/)cue\\.mod\\/module\\.cue$/'],
  matchStrings: [String.raw`"github\.com/(?<depName>[\w.-]+/[\w.-]+)@v\d+"\s*:\s*\{?\s*v\s*:\s*"(?<currentValue>v\d+\.\d+\.\d+)"`],
  datasourceTemplate: 'github-tags',
  versioningTemplate: 'semver',
};

function options(target) {
  const enabledManagers = managers(target.Ecosystems);
  return {
    enabledManagers,
    baseBranchPatterns: [target.Branch],
    customManagers: enabledManagers.includes('custom.regex') ? [cueModules] : [],
    nix: {enabled: enabledManagers.includes('nix')},
    // Moving a module to another major requires rewriting its import path.
    packageRules: [{matchManagers:['custom.regex'],matchUpdateTypes:['major'],enabled:false}],
  };
}

function select(files, target) {
  const names = target.Ecosystems;
  if (files.npm) files.npm = files.npm.filter(({managerData: m = {}}) =>
    names.includes(m.pnpmLockFile ? 'pnpm' : m.yarnLock ? 'yarn' : 'npm'));
  if (files.regex && !names.includes('cue')) {
    for (const f of files.regex) f.deps = f.deps.filter(d => d.depName === 'cuenv/cuenv');
  }
}

// cuenv's FlakeLockAnalyzer hashes reachable direct inputs once each. Follows
// references reuse the target. Local path inputs need the source tree, so hold.
function runtimeDigest(text) {
  const {root,nodes} = JSON.parse(text);
  const seen = new Set(), hashes = [];
  function visit(key) {
    if (Array.isArray(key) || seen.has(key)) return;
    seen.add(key);
    const node = nodes[key];
    if (key !== root) {
      if (!node?.locked?.narHash) throw Error('unlocked or local flake input');
      hashes.push(node.locked.narHash);
    }
    for (const child of Object.values(node.inputs || {})) visit(child);
  }
  visit(root);
  const digest = createHash('sha256');
  for (const hash of hashes.sort()) digest.update(hash).update('\0');
  return 'sha256:'+digest.digest('hex');
}

function syncRuntime(config,source) {
  const updated = config.updatedArtifacts.find(f=>f.path==='flake.lock');
  if (!updated) return;
  const lock = source.tree.find(f=>f.path==='cuenv.lock');
  if (!lock) return;
  const flake = source.tree.find(f=>f.path==='flake.lock');
  if (!flake) throw Error('missing base flake.lock');
  const [text,base] = source.read([lock,flake]).map(b=>b.toString());
  if (!/^version = [45]$/m.test(text)) throw Error('unsupported cuenv.lock');
  const before = runtimeDigest(base), after = runtimeDigest(updated.contents);
  const contents = text.replace(/^\[runtimes\.[^\n]+\]\n(?:[^\[\n].*\n|\n)*/gm,section=>{
    if (!/^lockfile = "flake\.lock"$/m.test(section)) return section;
    if (!section.includes('digest = "'+before+'"')) throw Error('stale cuenv.lock runtime');
    return section.replace(before,after);
  });
  if (contents!==text) config.updatedArtifacts.push({path:'cuenv.lock',type:'addition',contents});
}
function plan(files,root,base) {
  const target = JSON.parse(fs.readFileSync('/run/upkeep/target.json'));
  select(files,target);
  if (target.Ecosystems.includes('cuenv')) {
    module.exports.source = require('./preflight.js').checkout(root,base);
  }
  return target;
}
module.exports = {options, managers, select, plan, syncRuntime, runtimeDigest, cueModules};
