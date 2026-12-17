// Use the same matcher that the pinned Renovate binary uses for real updates.
import {matchesGlob} from 'node:path';
import assert from 'node:assert/strict';
import {applyPackageRules} from '/usr/local/renovate/dist/util/package-rules/index.js';
import config from '/opt/upkeep/propose.js';

assert.equal(config.minimumReleaseAge, null);
assert.ok(config.packageRules.every(rule => rule.minimumReleaseAge == null));
assert.equal(config.automerge, false);
for (const path of ['kubernetes/management/providers/core-v1.15.0.yaml', 'kubernetes/management/cert-manager/cert-manager-v1.21.3.yaml']) {
  assert.ok(config.ignorePaths.some(pattern => matchesGlob(path, pattern)));
}

function rule(packageName, overrides = {}) {
  return applyPackageRules({
    packageName, depName: packageName, manager: 'gomod', datasource: 'go',
    versioning: 'go-mod-directive', currentValue: 'v0.36.2', newValue: 'v0.37.4',
    updateType: 'minor', packageRules: config.packageRules, ...overrides,
  });
}
for (const name of ['api', 'client-go', 'apiextensions-apiserver', 'apimachinery', 'apiserver', 'component-base', 'kms', 'streaming']) {
  const update = await rule('k8s.io/' + name);
  assert.equal(update.groupName, 'Kubernetes Go modules');
  assert.ok(update.postUpdateOptions.includes('gomodTidy'));
}
assert.equal((await rule('k8s.io/utils', {currentValue: 'v0.0.0-20260101-abc', updateType: 'digest'})).groupName, undefined);
assert.equal((await rule('example.org/independent')).groupName, undefined);
assert.equal((await rule('example.org/k3s')).enabled, false);
for (const name of ['react', 'react-dom', '@types/react', '@types/react-dom']) {
  assert.equal((await rule(name, {manager: 'npm', datasource: 'npm'})).groupName, 'React and React DOM');
}
for (const name of ['eslint', '@eslint/js']) {
  const opts = {manager: 'npm', datasource: 'npm'};
  assert.equal((await rule(name, opts)).groupName, undefined);
  assert.equal((await rule(name, {...opts, updateType: 'major'})).groupName, 'ESLint peers');
}
