// Only lookup mode can reach registries. Ignore repository settings and scripts.
module.exports = {
  ...require('./config.js'),
  dryRun: 'lookup',
  internalHostAccess: 'block',
  binarySource: 'global',
  fetchChangeLogs: 'off',
  customDatasources: {
    goReleases: {
      defaultRegistryUrlTemplate: 'https://go.dev/dl/?mode=json&include=all',
      format: 'json',
      transformTemplates: [
        '{"releases": [$[stable = true].{"version": $substringAfter(version, "go")}]}',
      ],
    },
  },
  packageRules: [
    {
      matchDatasources: ['golang-version'],
      overrideDatasource: 'custom.goReleases',
      rangeStrategy: 'bump',
    },
    {matchManagers: ['gomod'], matchDepTypes: ['indirect'], enabled: true},
    {matchDatasources: ['kubernetes-api'], enabled: false},
  ],
};
