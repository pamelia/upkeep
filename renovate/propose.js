// Self-hosted settings are owned by the operator. Repository config cannot
// enable automerge or change the allowed commands, credentials or host rules.
const fs = require('node:fs');
const config = require('./lookup.js');
const repo = process.env.UPKEEP_REPOSITORY;
if (!/^[\w-]+\/[\w.-]+$/.test(repo || '')) throw new Error('one repository is required');
const token = fs.readFileSync('/run/upkeep/token', 'utf8').trim();
if (!token) throw new Error('missing installation token');
const target = process.env.UPKEEP_GITHUB_POLICY ? JSON.parse(fs.readFileSync('/run/upkeep/target.json', 'utf8')) : null;
if (target && (target.Repository !== repo || target.Propose !== (process.env.UPKEEP_PROPOSE === 'true'))) {
  throw Error('worker target mismatch');
}
const options = target ? require('./ecosystems.js').options(target) : {};
module.exports = {
  ...config,
  platform: 'github',
  nix: {enabled:false},
  customManagers: [],
  ...options,
  // Generated clusterctl bundles must move with inventory and bootstrap pins.
  ignorePaths: [...config.ignorePaths, '**/gotk-components.yaml', '**/release.yaml',
    '**/kubernetes/management/providers/**', '**/kubernetes/management/cert-manager/**'],
  rebaseWhen: 'behind-base-branch',
  token,
  repositories: [repo],
  dryRun: process.env.UPKEEP_PROPOSE === 'true' ? null : 'full',
  autodiscover: false,
  dependencyDashboard: {enabled: false},
  platformCommit: 'enabled',
  branchPrefix: 'mp/upkeep/',
  semanticCommits: 'enabled',
  semanticCommitType: 'chore',
  semanticCommitScope: 'deps',
  prFooter: '',
  prHourlyLimit: 2,
  prConcurrentLimit: 5,
  automerge: false,
  stopUpdatingLabel: 'upkeep-repair',
  minimumReleaseAge: null,
  internalChecksFilter: 'strict',
  // The App reads statuses. Posting Renovate statuses would require a
  // separate write permission and can abort PR creation after the push.
  statusCheckNames: {
    minimumReleaseAge: null,
    artifactError: null,
    configValidation: null,
    mergeConfidence: null,
  },
  packageRules: [
    ...config.packageRules,
    ...(options.packageRules || []),
    ...(target?.Security?.PinDigests ? [
      {matchDatasources:['docker'],pinDigests:true},
      {matchManagers:['github-actions'],pinDigests:true},
    ] : []),
    // CI changes need separate authority. Inline deployment overrides,
    // generated controllers and owned application images need their owner.
    ...(target?.Ecosystems.includes('github-actions') ? [] : [{matchManagers: ['github-actions'], enabled: false}]),
    {matchPackageNames: ['/(^|[/._-])k3s($|[/._-])/i'], enabled: false},
    {matchPackageNames: ['ghcr.io/' + repo, 'ghcr.io/' + repo + '/**'], enabled: false},
    {matchManagers: ['flux'], matchDatasources: ['helm'], additionalBranchPrefix: '{{parentDir}}-'},
    {matchManagers: ['gomod'], postUpdateOptions: ['gomodTidy']},
    // Release trains share APIs. Leave independently versioned pseudo-versions
    // (e.g. utils and kube-openapi) on their own branches.
    {
      matchManagers: ['gomod'],
      matchPackageNames: ['/^k8s[.]io[/]/'],
      matchCurrentVersion: '/^v?0[.][1-9][0-9]*[.][0-9]+$/',
      matchUpdateTypes: ['minor', 'patch'],
      groupName: 'Kubernetes Go modules',
      additionalBranchPrefix: '{{parentDir}}-',
    },
    {
      matchManagers: ['npm'],
      matchPackageNames: ['eslint', '@eslint/js', 'eslint-plugin-*', 'typescript-eslint'],
      matchUpdateTypes: ['major'],
      groupName: 'ESLint peers',
      additionalBranchPrefix: '{{parentDir}}-',
    },
    {
      matchManagers: ['npm'],
      matchPackageNames: ['react', 'react-dom', '@types/react', '@types/react-dom'],
      groupName: 'React and React DOM',
      additionalBranchPrefix: '{{parentDir}}-',
    },
  ],
};

// Apply grouping after the existing exclusions and manager-specific rules.
// The complete path keeps manifests in different subtrees on distinct refs.
const mode = process.env.UPKEEP_BATCH_MODE || 'individual';
if (!['individual', 'per-manifest', 'all'].includes(mode)) throw Error('invalid batch mode');
if (mode === 'per-manifest') {
  module.exports.packageRules.push({
    matchUpdateTypes: ['minor', 'patch'],
    groupName: '{{{packageFile}}} dependencies',
    groupSlug: 'non-major',
    additionalBranchPrefix: 'batch/{{{packageFile}}}/',
    prPriority: 1,
  });
} else if (mode === 'all') {
  module.exports.packageRules.push({
    matchPackageNames: ['*'],
    groupName: 'all dependencies',
    groupSlug: 'all-dependencies',
    additionalBranchPrefix: '',
    separateMajorMinor: false,
    separateMultipleMajor: false,
    separateMultipleMinor: false,
    separateMinorPatch: false,
  });
}

if (target?.SplitFailedBatches) {
  module.exports.packageRules.push({
    matchManagers:['dockerfile'], matchPackageNames:['python'],
    matchCurrentValue:'/^3[.][0-9]+-slim-bookworm$/', separateMultipleMinor:true,
  });
}
if (process.env.UPKEEP_CONTINUOUS === 'true') {
  // A deferred candidate must not cause Renovate to close an existing PR.
  module.exports.pruneStaleBranches = false;
  module.exports.packageRules.push({
    matchManagers: ['dockerfile'], matchPackageNames: ['python'],
    matchCurrentValue: '/^3[.][0-9]+-slim-bookworm$/', separateMultipleMinor: true,
  });
}

if (process.env.UPKEEP_REFRESH_BRANCH) {
  // Extract only the affected proposal inputs. The pinned branch writer also
  // checks the open PR number and exact branch head before updating it.
  if (process.env.UPKEEP_CONTINUOUS !== 'true' || process.env.UPKEEP_QUEUE !== 'apply' ||
      !/^mp\/upkeep\/[\w./-]+$/.test(process.env.UPKEEP_REFRESH_BRANCH) ||
      !/^[a-f0-9]{40}$/.test(process.env.UPKEEP_REFRESH_HEAD) ||
      !/^[1-9]\d*$/.test(process.env.UPKEEP_REFRESH_PR)) throw Error('invalid refresh');
  // A repository batch must never be regenerated from a partial inventory.
  if (mode !== 'all') module.exports.includePaths = JSON.parse(process.env.UPKEEP_REFRESH_PATHS);
  module.exports.pruneStaleBranches = false;
}
