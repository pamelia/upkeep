FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS toolchain
FROM node:26.15.0-slim@sha256:d1bc497dd8ceb2b022365a924f667bca16d1cfe64079911ede70f426a8346818 AS npm
# Reuse the patched tar package from Renovate in the final image.
# npm reads bundled dependencies even in package-lock-only mode. Adapt
# pacote's stream consumer to tar 8's async input API without changing its
# extraction options. Review this patch whenever the pinned source changes.
WORKDIR /usr/local/lib/node_modules/npm/node_modules
RUN rm -r tar && echo '97dbf9a402ad3329c517aa35928da4c115a2e3a77b51f513729a8e253ee1144a  pacote/lib/fetcher.js' | sha256sum -c -
RUN node <<'JS'
const fs = require('node:fs');
const path = 'pacote/lib/fetcher.js';
const source = fs.readFileSync(path, 'utf8');
const patched = source.replace(/  #extract \(dest, tarball\) \{[\s\S]*?^  \}/m, `  async #extract (dest, tarball) {
    await tar.x({ ...this.#tarxOptions({ cwd: dest }), input: tarball })
    return {
      resolved: this.resolved,
      integrity: this.integrity && String(this.integrity),
      from: this.from,
    }
  }`);
if (patched === source) throw new Error('unexpected pacote source');
fs.writeFileSync(path, patched);
JS
FROM ghcr.io/renovatebot/renovate:45.61.0@sha256:0f16f4775c300d3edb661f6c93842921ff0a19bf1400bef28aad93bc4b7957aa
USER root
# Drop this override when Renovate ships js-yaml >= 4.3.3. Keep the
# existing pnpm links and argparse dependency, replacing only the package.
ADD --checksum=sha256:a8204ded396592e771777d42bf8772892b99cb5c785bff889e7a430cf761fb3c https://registry.npmjs.org/js-yaml/-/js-yaml-4.3.3.tgz /tmp/js-yaml.tgz
RUN set -eu; cd /usr/local/renovate/node_modules/.pnpm/js-yaml@4.3.2/node_modules; \
    rm -r js-yaml && mkdir js-yaml && tar --no-same-owner -xzf /tmp/js-yaml.tgz -C js-yaml --strip-components=1 && \
    rm /tmp/js-yaml.tgz && node -e "require('node:assert/strict').equal(require('./js-yaml').load('ok: true').ok, true)"
# jq runs alongside Renovate in reporting pipelines. Use the bundled binary
# directly so only Renovate initializes Containerbase's shared cache.
RUN set -eu; set -- /opt/containerbase/tools/jq/*/bin/jq; \
    test "$#" -eq 1 && test -x "$1" && ln -sf "$1" /usr/local/bin/jq
# The pinned image also bundles tar 7 for Yarn and node-gyp. Use Renovate's
# patched copy for both consumers. Recheck this override on base image bumps.
RUN set -eu; cd /usr/local/renovate/node_modules/.pnpm; \
    test -d tar@8.2.2/node_modules/tar; \
    for link in */node_modules/tar; do \
      if [ "$(readlink "$link" || true)" = ../../tar@7.5.24/node_modules/tar ]; then \
        ln -sfn ../../tar@8.2.2/node_modules/tar "$link"; \
        node -e 'const t = require(process.argv[1]); if (!t.x || !t.c) process.exit(1)' "./$link"; \
      fi; \
    done; \
    rm -r tar@7.5.24
# The base provides Node.js without npm. With binarySource=global, Renovate
# needs the CLI to refresh package-lock.json as well as package.json.
COPY --from=npm /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
RUN ln -s /usr/local/renovate/node_modules/.pnpm/tar@8.2.2/node_modules/tar /usr/local/lib/node_modules/npm/node_modules/tar && \
    ln -s /usr/local/lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm && \
    npm --version
# Renovate runs go mod tidy for Go proposals with binarySource=global.
COPY --from=toolchain /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
# Hook after registry lookup and before publishing. Fail the build on any
# upstream source drift. One-shot commands retain upstream behaviour.
WORKDIR /usr/local/renovate/dist/workers/repository
RUN echo '50c316f3b79de98c2bf532a986116d0423ff864efeb2d52146443d55511811f4  updates/branchify.js' | sha256sum -c - && \
    echo '546f15bc907bbd0be79f2097d308027bd43f1c41c06b6ef2d1d9cadf111b82d0  process/extract-update.js' | sha256sum -c - && \
    echo 'f99699fe032a48bdbbd9614952ba8d1e74cf168a631dc66778395a23c4a2d044  update/branch/index.js' | sha256sum -c -
RUN node <<'JS'
const fs = require('node:fs');
function insert(path, marker, extra) {
  const src = fs.readFileSync(path, 'utf8');
  if (src.split(marker).length !== 2) throw Error('unexpected upstream implementation');
  fs.writeFileSync(path, src.replace(marker, extra+'\n'+marker));
}
insert('updates/branchify.js', 'const groupBranches = new Set(updates.filter((u) => u.groupName).map((u) => u.branchName));',
  `if (process.env.UPKEEP_GITHUB_POLICY) {
     (await import('/opt/upkeep/security.js')).default.filter(updates);
     await (await import('/opt/upkeep/batches.js')).default.split(updates);
   }`);
insert('process/extract-update.js', 'const { branches, branchList } = await branchifyUpgrades(config, packageFiles);',
  `if (process.env.UPKEEP_GITHUB_POLICY) {
     const {GlobalConfig} = await import('../../../config/global.js');
     const {readLocalFile} = await import('../../../util/fs/index.js');
     const revision = await scm.getBranchCommit(config.baseBranch);
     const target = (await import('/opt/upkeep/ecosystems.js')).default.plan(packageFiles,
       GlobalConfig.get('localDir'), revision);
     await (await import('/opt/upkeep/security.js')).default.plan(target,packageFiles,readLocalFile);
     await (await import('/opt/upkeep/batches.js')).default.plan(config, packageFiles, target, revision, readLocalFile);
   }
   if (process.env.UPKEEP_CONTINUOUS === 'true') {
     const {readLocalFile,ensureCacheDir} = await import('../../../util/fs/index.js');
     const {GlobalConfig} = await import('../../../config/global.js');
     await (await import('/opt/upkeep/decisions.js')).default.plan(config, packageFiles, readLocalFile,
       GlobalConfig.get('localDir'), await scm.getBranchCommit(config.baseBranch), await ensureCacheDir('go'));
   }`);
insert('process/extract-update.js', 'sortBranches(branches);',
  `if (process.env.UPKEEP_REFRESH_BRANCH) {
     const only = branches.filter(b => b.branchName === process.env.UPKEEP_REFRESH_BRANCH);
     branches.splice(0, branches.length, ...only);
   }`);
insert('update/branch/index.js', 'if (branchPr) {\n\t\tconfig.rebaseRequested = await rebaseCheck(config, branchPr);',
  `if (process.env.UPKEEP_REFRESH_BRANCH &&
       (!branchExists || config.branchName !== process.env.UPKEEP_REFRESH_BRANCH ||
        String(branchPr?.number) !== process.env.UPKEEP_REFRESH_PR ||
        await scm.getBranchCommit(config.branchName) !== process.env.UPKEEP_REFRESH_HEAD)) {
     return {branchExists,result:'no-work'};
   }`);
// Renovate aborts the entire repository for a new release with a missing
// artifact. Retry this branch next scan without caching a lockfile rejection.
insert('update/branch/index.js', 'throw new Error(MANAGER_LOCKFILE_ERROR);',
  `if (process.env.UPKEEP_CONTINUOUS === 'true') {
     logger.debug({branchName:config.branchName}, "lock file failed for fresh release");
     await scm.checkoutBranch(config.baseBranch);
     return {branchExists, result:'no-work'};
   }`);
insert('update/branch/index.js', 'commitSha = await commitFilesToBranch(config);',
  `if (process.env.UPKEEP_GITHUB_POLICY) {
     if (!await (await import('/opt/upkeep/security.js')).default.permit(config)) {
       logger.warn({branchName:config.branchName},"Upkeep security policy held proposal");
       await scm.checkoutBranch(config.baseBranch);
       return {branchExists,result:'no-work'};
     }
     (await import('/opt/upkeep/github.js')).default.prepare(config);
   }
   if (process.env.UPKEEP_CONTINUOUS === 'true' && !(await import('/opt/upkeep/decisions.js')).default.permit(config,
       cuenv => logger.debug({branchName:config.branchName,cuenv}, "Upkeep cuenv preflight"))) {
     logger.debug("Proposal held by Upkeep preflight");
     await scm.checkoutBranch(config.baseBranch);
     return {branchExists, result:'no-work'};
   }`);
JS
WORKDIR /usr/src/app
USER 12021:12021
COPY renovate/*.js /opt/upkeep/
# pip_requirements invokes hashin on PATH for each updated hashed pin.
COPY --chmod=755 renovate/hashes.js /usr/local/bin/hashin
COPY upkeep /usr/local/bin/upkeep
ENTRYPOINT ["/usr/local/bin/upkeep"]
CMD []
