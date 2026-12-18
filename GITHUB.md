# Upkeep with GitHub alone

Use this for repositories whose acceptance test is a green pull request.
No Kubernetes API, Flux controller, deployment, persistent journal or long-running
Upkeep service is needed. A scheduler starts one job per repository. Choose one
scheduler for each repository to avoid overlapping writes.

| Target mode | What happens when writes are enabled |
| --- | --- |
| `propose` | Open dependency PRs and leave merging to the repository. |
| `ci` | Also squash at most one eligible PR per run when `merge.enabled` is true. |
| `gitops` | Use the [existing Flux coordinator](AUTOMATION.md) with its deployment checks and observation window. |

Older automation chart targets without a mode retain their current behavior.
Use separate Helm releases for GitOps and GitHub-only targets. Keep each
repository under a single coordinator. By default GitHub-only jobs finish at merge. To gate subsequent merges on
a deployment or release, configure [verification checks](VERIFICATION.md).
The GitHub worker holds no deployment credentials and performs no rollback.

## Start in preview

Copy [the example](examples/github/targets.yaml) into a trusted operator
repository. Replace the repository, default branch and check names.

```yaml
targets:
  - repository: example/service
    branch: main
    mode: ci
    schedule: "17 * * * *"
    batchMode: per-manifest
    ecosystems: [cargo, bun, dockerfile]
    bunNix: true
    propose: false
    merge:
      enabled: false
      requiredChecks: [upgrade-gate]
      requireAllChecks: true
      allowMajor: false
```

1. Validate offline with `go run . github validate examples/github/targets.yaml`.
   Unknown fields and duplicate repositories fail before any GitHub request.
2. Run one of the jobs below with both write switches off. Inspect the preview
   for lockfile failures, held changes and unexpected update scope.
3. Set `propose: true` to open PRs. Verify that CI runs on the bot branches.
4. For automatic merges, protect the default branch, require the named
   GitHub Actions checks and up-to-date branches, enable squash merges and
   forbid App bypass. Set `mode: ci` and `merge.enabled: true` together.
   Existing preview or proposal-only branches need fresh proposals under
   this policy or manual review. Stop running jobs before disabling writes.

Use hourly or daily UTC schedules such as `17 * * * *` or `17 6 * * *`.
Helm reads this field. The other examples are one-shot jobs, so match their
external timer to this value. Jobs check open PRs first, then scan the
default branch. A new PR is eligible on a subsequent invocation.

## Repository access

Create a dedicated [GitHub App](AUTOMATION.md#register-locally) and
install it only on intended repositories. Give it Contents and Pull requests
write and Checks, Commit statuses, Issues and Actions read. Only add
Workflows write and approve that permission on the installation if you
explicitly list `github-actions` and want to publish workflow edits.
Treat workflow changes as privileged. Keep operator credentials and policy
outside the managed repository, particularly when updating Actions.

Supply three private files named `app-id`, `slug` (without `[bot]`) and
`private-key.pem` (RSA PKCS#1). Never commit them. The prepare process
reads the App key and creates a short-lived repository-scoped token.
Only the token, bot name and normalized target reach the worker. Use
a fresh private directory for each job and destroy it afterwards. Run on
trusted repositories and isolated hosts. Package managers can consume
repository configuration and contact registries.

## Build the worker

The regular image supports Go, npm, Dockerfile and workflow updates.
The extended image adds Cargo, Bun and bun2nix. The main build publishes
the extended image as `ghcr.io/pamelia/upkeep-github` after scanning.
Use a digest from the build summary for deployment. Until this change is
released, build the matching images from this checkout on a native Docker host.

```sh
CGO_ENABLED=0 GOOS=linux go build -trimpath -o upkeep .
docker build -t upkeep:check .
docker build -f Dockerfile.github -t upkeep:github .
```

### Docker Compose

Edit `examples/github/targets.yaml`. Run as a non-root user who can read
the App files and use Docker. Use an absolute path for the private directory.

```sh
export APP_DIR="$HOME/.config/upkeep/app"
export TARGET=example/service
export UPKEEP_IMAGE=upkeep:github
./examples/github/run.sh
```

The [wrapper](examples/github/run.sh) runs the two [Compose services](examples/github/compose.yaml)
in order with separate mounts. Schedule the wrapper with cron and prevent
overlap, for example with `flock -n` on Linux. For multiple targets, call
the wrapper once per repository with a different `TARGET`.

### GitHub Actions

Copy [the workflow](examples/github/upkeep.yml) to `.github/workflows/upkeep.yml`
in the trusted operator repository. Preserve `examples/github/{run.sh,compose.yaml,targets.yaml}`
and the executable bit on the script. Configure repository variables
`UPKEEP_TARGET`, `UPKEEP_IMAGE` (an accessible image pinned by digest),
`UPKEEP_APP_ID` and `UPKEEP_APP_SLUG`. Store the PEM as the Actions
secret `UPKEEP_PRIVATE_KEY`. Authenticate to the registry before the
job if the image is private. Run manually on the default branch first.
This workflow uses the GitHub App for repository operations so proposal
branches trigger the managed repository's normal CI.

### Standalone Linux and systemd

The [timer and two services](examples/github/systemd) run the native Linux
binary. The worker also needs the matching patched Renovate distribution,
`/opt/upkeep/*.js`, Node, Git and the selected package managers. Stock
Renovate lacks the pre-commit policy and bun2nix hook. One way to provision
the exact runtime without a Docker daemon at runtime is to export the
trusted image on a build host for the same CPU architecture.

```sh
id=$(docker create upkeep:github)
docker export "$id" > upkeep-root.tar
docker rm "$id"
```

On an isolated Linux host with systemd, create an unprivileged `upkeep`
user and group. Install the root filesystem into a new root-owned
`/opt/upkeep-root` and copy its statically linked `usr/local/bin/upkeep`
to the host's `/usr/local/bin/upkeep`. Add a worker-only systemd drop-in
at `/etc/systemd/system/upkeep.service.d/root.conf` when using this root.

```ini
[Service]
RootDirectory=/opt/upkeep-root
MountAPIVFS=yes
BindReadOnlyPaths=/etc/resolv.conf
```

The signing key stays on the host. Store the App files under root-only
`/etc/upkeep/app` and one target in `/etc/upkeep/targets.yaml` readable
by the service user. Copy the three example units to `/etc/systemd/system`.
The prepare unit uses systemd credentials. The worker uses the temporary
`/run/upkeep` directory. systemd removes it when the worker stops.

```sh
systemctl daemon-reload
systemctl start upkeep.service
journalctl -u upkeep-prepare.service -u upkeep.service
systemctl enable --now upkeep.timer
```

### Helm without Flux

Use the same targets file as Helm values. Create the App Secret named
`upkeep-app` in a restricted namespace first. Set `IMAGE_WITH_DIGEST`
to the full worker reference.

```sh
helm template upgrades charts/automation -n updates \
  -f examples/github/targets.yaml --set enabled=true \
  --set-string image="$IMAGE_WITH_DIGEST"
```

Review and apply through your normal deployment process. The chart renders
a ConfigMap and one CronJob per target. The pod has no service account token,
cluster roles, coordinator or PVC. GitHub-only settings belong on the target.

## Policy and limitations

- Choose `gomod`, `npm`, `bun`, `cargo`, `dockerfile` and/or `github-actions`.
  See [additional ecosystems](#additional-ecosystems) for more managers. Only the selected managers run. Use `individual`, `per-manifest`
  or `all` for batching. For multiple Cargo workspaces with coupled exact
  pins, test `all` in preview. An entire batch must qualify for merging.
- `bunNix: true` converts a changed root text `bun.lock` with the pinned
  bun2nix 2.1.2 in a temporary directory. This supports lockfile version 1.
  Unsupported formats, nested locks and failed generation block publication.
  No project flake or repository-provided generator runs.
- `repairMode: preview` or `propose` opts into [Go repairs](AUTOMATION.md#repair-a-failed-go-update)
  with `gomod` and proposal writes enabled. Multi-commit repairs stay in
  manual review. Continuous queue maintenance and cuenv preflight remain
  features of the continuous installation.
- Merge approval requires a verified single App commit directly on the live
  base, a matching policy fingerprint, a clean same-repository PR and only
  recognized modified dependency files. New files stay in review. Only
  minor, patch, digest and pin changes qualify by default. `allowMajor`
  also permits major updates. Unclassified changes stay in review.
- Named checks must be unique successful GitHub Actions jobs on the exact
  head. The default name is `upgrade-gate`. By default all returned checks
  and legacy statuses must also succeed. Skips, pending results and incomplete
  result sets block merging. Set `requireAllChecks: false` to consider only
  the named checks and repository protection rules. The job considers the
  oldest 100 open PRs on the branch and holds results over 100 checks,
  statuses or changed files. GitHub enforces branch protection at merge.

## Additional ecosystems

Build the optional tools image after the GitHub worker with
`docker build -f Dockerfile.ecosystems -t upkeep:ecosystems .` and use its
digest for GitHub-only targets. The image includes uv, Poetry, Helm, pnpm,
Yarn Classic and Nix. The job still has a read-only root filesystem. Only
enable package managers for trusted sources. Private index authentication,
project-provided plugins and scripts are outside this configuration.

| Ecosystem | Dependency inputs and lock handling |
| --- | --- |
| `python` | Python requirements, pyproject.toml, uv.lock and poetry.lock. For hashed requirements, exact unqualified PyPI pins get the release's non-yanked SHA-256 hashes. |
| `terraform`, `opentofu` | Both names select the Terraform manager for .tf and .tofu files, including provider checksums in .terraform.lock.hcl. Require your own plan check. Upkeep never runs apply. |
| `compose` | Docker Compose image tags and digests. |
| `helm` | Chart.yaml dependencies, existing Chart.lock and values.yaml image pins. |
| `pnpm`, `yarn` | Select JavaScript workspaces by their lockfiles. Enable npm independently for package-lock.json. Use an operator-built image for a different package manager generation. |
| `nix` | Flake inputs and flake.lock, with a temporary local store. |
| `cue` | Same-major version pins in cue.mod/module.cue for GitHub modules with a major suffix and stable v-prefixed tags. |
| `cuenv` | Select just the cuenv module, or pair with nix to synchronize a root flake.lock change into existing v4/v5 cuenv.lock runtime digests. Unrelated provider and tool locks stay untouched. |

The cuenv adapter hashes tracked transitive NAR hashes without evaluating
repository CUE tasks. Local path inputs without hashes, unsupported lock
versions and mismatched base digests block generation. Use a CI check for
the project's own CUE registry and lock validation. The new managers are
opt-in for GitHub jobs. Existing Flux rollout eligibility remains unchanged.

## Split a failing batch

A CI target with proposals and merges enabled can opt in to automatic
bisection. Add these fields to the target.

```yaml
batchMode: per-manifest
splitFailedBatches: true
compatibilityGroups:
  - [api-client, api-runtime]
```

On each scan, Upkeep looks at the 100 most recently updated PRs, including
closed parents. A completed failure of a named GitHub Actions check on a
signed bot proposal triggers a split only for that base commit, policy and
set of package versions. Subsequent failures bisect the children. Each gets
fresh lockfiles and its own checks. The usual PR rate limits and one merge
per scan still apply. A failing singleton or inseparable group stays in review.
A new base, a successful rerun or a changed candidate set resets the split.

Within each branch, the worker keeps React, ESLint, Kubernetes Go modules
and explicit groups together. For npm package-lock files it checks installed
peer ranges and moves a provider with a compatible direct consumer when
both are available. Missing peer metadata and incompatible providers defer
that update. For Python slim-bookworm Docker upgrades with exact hashed
wheel requirements it tries up to three candidate minor versions. Other
compatibility decisions rely on the repository's required CI checks.

## Security policy

The optional target settings below apply to GitHub jobs. Keep the target
file under operator control. Changes invalidate previous merge approvals.

```yaml
security:
  minimumAgeHours: 72
  expediteAlerts: true
  denyPackages: [example-untrusted-package]
  pinDigests: true
  npmKeys: []
```

An age greater than zero holds releases with missing or recent timestamps.
Deny entries match exact dependency or registry names. Digest enforcement
requires SHA-256 for Docker updates and full commit SHAs for GitHub Actions.
Neither can be bypassed by an advisory.

With `expediteAlerts`, grant the App read access to Dependabot alerts. The
coordinator uses a separate read-only token and passes only matching fix
metadata to the worker. It considers up to 1,000 open high or critical
[alerts](https://docs.github.com/en/rest/dependabot/alerts) per scan. An exact
first patched version for a direct dependency in the same manifest gets
priority and skips the wait. This covers npm (including package-lock.json),
Cargo, Go, Python and Actions when names and versions match exactly. It does
not change your scan schedule, major version policy or required checks.

For public npm projects, set `npmKeys` to a list of trusted base64 DER P-256
public keys from the [registry signature format](https://docs.npmjs.com/about-registry-signatures/).
Verify fingerprints independently and rotate the list as keys expire.
The worker checks the registry signature over package identity and integrity,
the exact tarball URL and the SHA-512 lock entry for each upgraded direct
package and changed transitive package. Missing signatures, unavailable
metadata and unsupported lock layouts hold the branch. Use a separate target
for this policy when using other JavaScript lock formats. This verifies
registry signatures, without making any claim about publisher provenance.
