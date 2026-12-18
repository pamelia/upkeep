// Only extract declared versions. No host credentials, registry lookups or writes.
module.exports = {
  platform: 'local',
  dryRun: 'extract',
  onboarding: false,
  requireConfig: 'ignored',
  allowScripts: false,
  allowPlugins: false,
  allowedCommands: [],
  ignorePaths: ['**/*.sops.{yaml,yml}', '**/node_modules/**', '**/vendor/**'],
  flux: { managerFilePatterns: ['/\\.ya?ml$/'] },
  kubernetes: { managerFilePatterns: ['/\\.ya?ml$/'] },
  nix: {enabled:true},
  customManagers: [require('./ecosystems.js').cueModules, {
    customType: 'regex',
    description: 'Tagged container images in inline Kustomize JSON patches',
    managerFilePatterns: ['/(^|\\/)kustomization\\.ya?ml$/'],
    matchStrings: [
      String.raw`path:\s*[^\s]+/(?:initContainers|containers)/\d+/image\s+value:\s*["']?(?<depName>[\w./-]+):(?<currentValue>[\w.-]+)(?:@(?<currentDigest>sha256:[a-f0-9]{64}))?`,
    ],
    datasourceTemplate: 'docker',
  }],
};
