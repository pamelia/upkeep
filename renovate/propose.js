// Self-hosted settings are owned by the operator. Repository config cannot
// enable automerge or change the allowed commands, credentials or host rules.
const fs = require('node:fs');
const config = require('./lookup.js');
const repo = process.env.UPKEEP_REPOSITORY;
if (!/^[\w-]+\/[\w.-]+$/.test(repo || '')) throw new Error('one repository is required');
const token = fs.readFileSync('/run/upkeep/token', 'utf8').trim();
if (!token) throw new Error('missing installation token');
module.exports = {
  ...config,
  platform: 'github',
  customManagers: [],
  ignorePaths: [...config.ignorePaths, '**/gotk-components.yaml', '**/release.yaml'],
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
  minimumReleaseAge: '48 hours',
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
    // CI changes need separate authority. Inline deployment overrides,
    // generated controllers and owned application images need their owner.
    {matchManagers: ['github-actions'], enabled: false},
    {matchPackageNames: ['/(^|[/._-])k3s($|[/._-])/i'], enabled: false},
    {matchPackageNames: ['ghcr.io/' + repo, 'ghcr.io/' + repo + '/**'], enabled: false},
    {matchManagers: ['flux'], matchDatasources: ['helm'], additionalBranchPrefix: '{{parentDir}}-'},
    {matchManagers: ['gomod'], postUpdateOptions: ['gomodTidy']},
    // The stable Go download feed has no release dates. Toolchain changes
    // are always review-only. Keep timestamps required for module updates.
    {
      matchManagers: ['gomod'],
      matchDepTypes: ['golang', 'toolchain'],
      minimumReleaseAgeBehaviour: 'timestamp-optional',
    },
  ],
};
