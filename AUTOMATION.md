# Optional GitHub App automation

For `mode: propose` or `mode: ci`, follow the [GitHub-only guide](GITHUB.md).
These targets fetch directly from GitHub and can run without Kubernetes.
Use `mode: gitops` or omit the mode for the existing Flux installation below.

Discovery works independently. The automation chart renders no resources by
default. Install it separately in a restricted namespace after reviewing the
App and the repository trust boundary. Keep the signing key out of the
discovery jobs. Use one coordinator and one persistent journal across all
repositories sharing a production environment.

## Continuous operation

Set `continuous: true` in the automation chart and choose an hourly
`proposalSchedule` such as `"17 * * * *"` (UTC). Keep `proposalsOnly: false`.
This replaces the automation CronJobs with a single-replica Recreate Deployment.
The existing proposal, repair, merge and recovery flags still apply. The
discovery chart is independent.

```sh
upkeep run         # Scheduler in the coordinator container
upkeep scan        # One discovery pass over /work/source and /work/revision
upkeep repair      # One repair pass, reading filtered inventory on stdin
upkeep reconcile   # One promotion tick using /settings/config.json and /state
```

These commands use different mounts. Run discovery without the App key.
Run repair with the repository token, bot identity and proposal environment
described below. Reconcile needs the signing key, projected read-only cluster
access and the existing promotion journal. Explicit scan directory and
reconcile config and state arguments remain supported.

The scheduler checks promotions every two minutes. It refreshes a separate
installation token for each worker on the hour at the selected minute. Each
worker container watches its own read-only memory volume for a new timestamp,
reserves that slot on disk before starting and has twenty minutes to finish.
A restart skips a claimed slot, even if a scan was interrupted. The next
hour retries normally. The scheduler only starts scans within five minutes
of their due time. Changing the schedule requires a rollout.

In continuous mode, each container writes a JSON startup record. The
coordinator logs each two-minute reconciliation result and each hourly
scan dispatch. Workers log scan starts, completions and skips. Match the
`repository` and UTC `slot` across containers to follow a scan. A skip
with reason `already_claimed` means a worker reserved the slot earlier,
even if it stopped before finishing. The cuenv runner logs one result
per preflight request (`ready`, `skip`, `failed` or `retry`) without task
output or file contents. Completion records include `durationMs`.

```sh
kubectl logs -n upkeep deployment/upkeep --all-containers --prefix --since=1h
```

The pod shares a network namespace. The coordinator alone mounts the signing
key, projected Kubernetes credentials and journal root. Each worker mounts
a separate scratch space and one PVC subdirectory derived from the SHA-256 of
the repository name. Budget 1 GiB of requested memory per repository. Use
only trusted images and restrict egress. Never mount the journal root or
the key in a proposal container. The optional operator hooks
`UPKEEP_PROPOSAL_HOOK` and `UPKEEP_RECONCILE_HOOK` run trusted Bash scripts in
place of the default commands. A reconcile hook receives the original
arguments. Keep scripts outside managed repositories and pin their contents.

Each worker stores rebuildable decisions in `/decisions/upkeep.db` using
the image's built-in Node SQLite library. The deployment journal remains
`/state/state.json` with its original lock and recovery rules. A missing
decision cache can repeat a lookup or notice but cannot authorize a merge.
The decision key includes the manifest path, package and target version.
Changed input fingerprints invalidate blockers. Unchanged blockers expire
after 24 hours and inactive records are removed after 30 days. Transitions
are available in `/tmp/decisions.jsonl` for the duration of a scan and until
the next one starts. Treat this file as untrusted dependency metadata.

The pinned Renovate build invokes checksum-guarded hooks during continuous
operation. After lookup the planner examines npm lockfile peer constraints
and groups eligible direct consumers with their dependency. It also checks
up to three Python 3 minor candidates for slim-bookworm images with adjacent,
fully hashed wheel-only requirements on Linux x86-64. Other packaging formats
still rely on CI. For exact pins in hashed requirements files the base
worker provides a Node-based `hashin` command. It refreshes SHA-256 hashes
from the matching PyPI release without installing the package. Unsupported
pins and artifact errors stop the branch before a push.
When a hashed `requirements.txt` has a tracked sibling `requirements.in`,
the continuous worker updates matching exact direct pins in the same proposal
before preflight. It preserves comments and leaves ranges, environment markers
and transitive dependencies out of the input edit.
When an artifact fails within two hours of release on a new branch,
continuous workers retry it on the next scan and continue with other branches.
Standalone npm lockfiles with a packages map receive an offline strict
`npm ci --dry-run`
with lifecycle scripts disabled. This validation accepts public npm registry
artifacts only. It does not install dependencies or execute application tests.
Stale branch pruning is disabled in this mode so deferral preserves open PRs.
For automatic cleanup, enable queue maintenance separately.

To migrate, drain the previous jobs outside the scan window and retain the
same PVC, targets and identity. Confirm a successful coordinator tick and
a full scheduled scan for each repository. To revert, stop the Deployment
before restoring the previous CronJobs on the same journal. Never initialize
a replacement journal in merge mode.

## Optional cuenv preflight

Continuous workers can run quick repository checks on proposed manifests
and lockfiles before a branch is written. Start with `propose: false`.
Use this only for repositories where you trust the code and dependencies
to execute on the pod network. The required GitHub checks still run on
every published proposal.

Add a `preflight` label to existing tasks in the root `env.cue`. For example,
this task checks whether the proposed lockfile still matches the manifest
without installing dependencies or invoking package scripts.

```cue
tasks: checkLock: {
    labels: ["preflight"]
    inputs: ["package.json", "package-lock.json"]
    command: "npm"
    args: ["ci", "--dry-run", "--ignore-scripts", "--offline", "--no-audit", "--no-fund"]
    hermetic: false
}
```

On the base revision, Upkeep discovers tasks with `cuenv task --output json`.
It selects all tasks labelled `preflight`, falling back to a single task or
group named `preflight` when no task has the label. It never guesses from
names such as `build`, `deploy` or `test`. A missing root `env.cue`, no matching
tasks or no affected tasks leaves the existing checks in force.

The runner stages the final proposed changes in a temporary Git repository
and uses `cuenv task --label preflight --affected --from HEAD` or its named
equivalent. cuenv selects tasks using their inputs and resolves dependencies.
Keep the selected graph short and avoid deployment commands, service credentials
and tasks that attempt to publish artifacts. Test the selection locally with
the same command and `--dry-run` after staging a sample dependency change.

### Runner setup

Use the `upkeep-automation-<version>.tgz` chart attached to an Upkeep
release. It pins the worker by digest. When the official runner passes
the publication scan, the chart also pins `ghcr.io/pamelia/upkeep-runner`.
The runner adds the checksum-verified Linux cuenv CLI to the same worker
build, which includes Git, Node.js, npm, Go and GNU timeout.

Preflight is off by default. To enable it for **all** repositories in
an existing continuous installation, add this setting to your values.

```yaml
cuenvPreflight: true
```

For a mix of repositories, leave the shared setting off and opt in only
the targets you trust. A target can also set `cuenvPreflight: false` to
opt out of a shared default.

```yaml
enabled: true
continuous: true
journalClaim: upkeep-journal
propose: false
targets:
  - repository: example/service
    branch: main
    namespace: gitops
    source: service
    cuenvPreflight: true
```

Trivy scans the entire runner image. Upkeep withholds the runner on fixable
HIGH or CRITICAL findings or when Trivy cannot identify the cuenv binary's
dependencies. For Rust releases the scan must identify the pinned cuenv
version and report versions for both rscue-evaluator and zip in the same
executable. The official 0.91.0 binaries include this metadata. Scanner
errors fail the build. When the runner
is withheld, the release chart works with preflight off. Enabling it
without a pinned runner fails during Helm rendering. Check the packaged defaults with `helm show values` before
upgrading. When installing from `charts/automation` in the source tree,
supply the worker `image` and any required runner digest yourself.

For additional tools, extend the matching runner image and scan the result.
Set `cuenvRunnerImage` to a digest such as
`registry.example.org/service-preflight@sha256:<digest>`. A shared image
setting only changes which image to use. A target-specific image also opts
that target in unless it explicitly sets `cuenvPreflight: false`.
Keep Node.js, `/opt/upkeep/cuenv-runner.js` and a compatible cuenv CLI
in the image. Allow access to any required CUE modules or vendor them.
Each check starts with a fresh home directory and no shared task cache.

The worker sends regular tracked files from the base Git tree and the final
edits to a per-target runner over a Unix socket. The runner has its own
scratch volume and no GitHub token, journal, Kubernetes API credentials or
Docker socket. It shares the pod network. Restrict egress and never use this
for untrusted code. Treat the runner image as trusted to read repository
contents and to report the result.

A failed check holds the whole batch. A timeout, missing runner, malformed
project, symlink, submodule or unsupported snapshot also holds publication.
Limits are 5,000 tracked files, 24 MiB for the base Git blob batch, 40 MiB
for the encoded request, 45 seconds for task execution and 100 seconds for
the request. Changes to CUE definitions, `cue.mod/` or `cuenv.lock` require
manual review when a preflight task is selected.

Preview reports `cuenv-failed` or `cuenv-retry` for blocked proposals.
The worker records decision transitions without task output or repository
contents. Both outcomes are checked again on the next proposal attempt.
Existing npm, Go and failed-proposal checks run first. This hook applies to
Renovate proposals and refreshes, including continuous previews. It does
not change one-shot scans, repair commits or the promotion gate.

## Batch dependency updates

Set `batchMode` in the automation chart. The global default is `individual`.
An optional target-level setting overrides it for one repository. Both
continuous workers and proposal CronJobs use this setting, including previews.

| Mode | PR scope |
| --- | --- |
| `individual` | Keep normal per-dependency PRs and existing compatibility groups such as React and its peers. |
| `per-manifest` | Combine minor and patch updates for the same manifest, including matching lockfile changes. Keep major updates and digests separate unless a compatibility group applies. |
| `all` | Request one repository-wide PR for eligible updates, including majors. A failure holds the whole batch. |

For example, to batch by manifest everywhere except one repository, add the
following keys to the existing settings. Keep the other fields of each target.

```yaml
batchMode: per-manifest
targets:
  - repository: example/service
    branch: main
    namespace: flux-system
    source: service
    batchMode: all
```

A batch uses one PR slot. All changes in it share one CI result and one
observation window when eligible for promotion. Use `per-manifest` for
automated delivery of several Go or npm updates in the same project.
Changes spanning directories, unrelated file types or unverified deployment
targets stay in review. Exclusions, artifact checks and
the required CI gate still apply. Grouping does not make an incompatible
version eligible. Existing PRs keep their original branches when switching
modes. Review any overlapping PRs before merging a new batch.

## Maintain existing PRs

With continuous operation, set `queueMode: preview` to see what the worker
would do. The default is `"off"`. Use `queueMode: apply` with `propose: true`
to allow one queue change per repository per pass. Merge authority remains
separate. Turn queue writes off before setting `observeOnly` or `onlyPR`.
A queue preview does not disable hourly proposals or coordinator merges.

While idle, each worker checks open PRs every two minutes. It can reuse
a failed disposition for ten minutes when the heads and base are unchanged.
The scheduler refreshes worker tokens on startup and at least every 40 minutes.
Maintenance never triggers a full scan. An operator can supply a trusted
`UPKEEP_QUEUE_HOOK` that runs `node /opt/upkeep/queue.js` and consumes JSON
events containing the PR number, head and outcome.

The worker only acts on a single verified bot commit on an open, same-repository
`mp/upkeep/` branch. Drafts, labels, assignments and requested reviewers hold
the PR out of cleanup. General pruning stays disabled.

- Close a superseded PR when the base already contains its changes. A failed
  npm lock-only PR can also be superseded when a newer signed PR includes
  every changed package record, including deletions.
- Defer a failed manifest-only npm PR when a recent peer blocker matches
  the package, requested range and current manifest and lockfile hashes.
  Rename the closed PR so a later compatible scan can propose it again.
- Recheck the PR and base before closing. Delete only the branch at the
  verified head using a conditional ref update. GitHub handles PR closure
  and branch deletion separately. A concurrent push can leave a branch
  behind for operator review.
- For a stale Go, npm or Dockerfile proposal with conflicts or a passed gate,
  limit Renovate to refreshing that branch. Attempt once per PR, head and
  base within seven days. The hourly scan still runs independently. Other
  failures stay open for review. A refresh must pass CI on the new head.

## Avoid repeating failed updates

In continuous mode the worker checks the final proposed Go files before
pushing a branch. It runs `go mod tidy -diff` in a temporary module using
tracked Go sources and the generated manifest and checksums. A nonempty
diff holds the whole proposal, including a batch. For example, adding a new
major version of an indirect module does nothing if all consumers still
import the old path. Tidy removes the unused entry and Upkeep records a
`waiting` decision. The repository's CI still decides compatibility.

This check runs with the bundled Go toolchain, workspace mode off, no
repository scripts or credentials, and a fresh module cache. It verifies
downloads from the worker's local proxy cache with public Go proxy fallback.
Local replacements, unavailable modules, oversized inputs and tool failures
hold publication for another attempt. A timeout does not establish a
dependency incompatibility.

With queue maintenance enabled, the worker also records failures from a
single completed GitHub Actions `upgrade-gate` on an eligible signed bot
commit. Both the queue and hourly publisher consult the worker's SQLite
database. A documentation-only commit leaves a failed proposal alone.
Successful proposals can still refresh to satisfy branch protection.
A successful rerun on a recorded head clears that failure once the worker
observes it. Rerun a flaky check on the original PR before closing it.

The database stores hashes of the proposed files and relevant base inputs.
For Go these include module files, checksums, Go sources under the module
and workspace files. Other proposals track the edited paths and adjacent
dependency manifests and locks. A changed proposal or changed inputs allow
a fresh check. The hashes survive restarts and PR closure. To allow Renovate
to reconsider a deferred version, change the PR title before closing it so
the ordinary closed-PR suppression rule does not apply. Existing repair,
review, CI and deployment checks still apply.

## Independent promotions

By default one rollout runs at a time. Set `independentQueues: true` only
for disjoint delivery targets with recovery disabled. The coordinator keeps
one lock and one journal. One repository can proceed while another observes
a rollout or remains frozen. Each still needs 30 minutes of healthy samples.
Shared Flux sources, published images, Deployments, CronJobs or API services block migration.

Set `proposalsOnly: true` **on a target** to keep its scheduled scans, PRs,
repairs and branch maintenance without automatic merges or rollout checks.
Keep the top-level `proposalsOnly` off. This option requires independent
queues. The target still identifies its repository, branch, namespace and
source. Omit `ciDriven`, deliveries, CronJobs, probes, `onlyPR` and
`observeOnly`. The chart grants no observation permissions for this target.
Other targets still require explicit delivery or CronJob mappings.

Finish any active promotion and resolve any freeze before switching a
repository to proposals only. The coordinator refuses to abandon either
state and keeps the existing journal intact.

Back up the locked journal and resolve any shared freeze before enabling
this option. The first tick atomically moves a pending promotion to its
unchanged target in the version 2 journal. Inspect `Repositories` by repository
name for `Active` and `Frozen`. An older reader or shared mode refuses version 2.
Use a compatible build for rollback. To return to version 1, drain all queues,
stop the coordinator, retain a backup and verify that no entry has active
work or a freeze. Only then remove `Repositories` and set `Version` to 1,
preserving all other fields. Never replay a pre-migration snapshot over
newer merges.

## Register locally

The helper supports a personal GitHub account. Build it on a trusted machine.
Run it in a deployment checkout with a SOPS creation rule that encrypts
Kubernetes Secret stringData for files ending in .sops.yaml. Choose a new
file outside all reconciled directories.

```sh
go build -o /tmp/upkeep-register ./cmd/register
cd /path/to/private-deployment-checkout
/tmp/upkeep-register -namespace updates -out upkeep-app.sops.yaml
```

Open the printed loopback link locally. Review the
[GitHub App manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest),
choose a unique name and approve only the repositories to be managed. The
private App requests contents and pull requests write, plus read access to
checks, statuses, issues and Actions. It has no webhook or workflow write
access. Renovate reads issues when initializing a repository even with the
dependency dashboard disabled. For older registrations, enable Issues read
and approve the change on the installation. Only proposer tokens request it. The helper checks the
callback session and writes a new encrypted Secret before opening installation.
Keep the local process running throughout. If registration fails after GitHub
creates the App, check the account settings and revoke any unused keys or App.
Never put this Secret, deployment inventory or installation details in Upkeep.

Review the encrypted file and provision it separately as Secret upkeep-app.
Restrict who may schedule pods or read secrets in its namespace. Require
protected branches with a current GitHub Actions upgrade-gate check, squash
merges and no bypass for the App. Protect CI and deployment configuration
through code review. A contents write token can modify repository files.
Treat the App and the proposer as privileged even in a PR-only rollout.
Scope outbound traffic to approved registries, GitHub, DNS, Kubernetes and
the probes as appropriate for your cluster.

## Start with a rehearsal

Supply a persistent volume claim supporting POSIX file locks, fsync and
atomic rename, accessible by UID and GID 12021. Keep the claim across
uninstalls. Supply an image pinned by digest and any private pull credentials.

```yaml
enabled: true
propose: false
enableMerges: false
enableRecovery: false
journalClaim: upkeep-state
targets:
  - repository: example/platform
    branch: main
    namespace: flux-system
    source: platform
    probes:
      - {url: "https://service.example.org/ready", status: 200}
```

```sh
helm template updates charts/automation -n updates -f /path/to/values.yaml \
  --set-string image="$IMAGE_WITH_DIGEST"
```

Use the default branch and the namespace containing the Flux source and its
Kustomizations. Probes must be trusted, reachable from the coordinator and
safe for repeated GET requests. Avoid secrets in URLs. Inspect the render
before applying it through your deployment system. Coordinator RBAC permits
listing Flux Kustomizations in the selected namespaces and getting individual
Deployments across namespaces. The coordinator has no Kubernetes write access.

1. With only `enabled` set, the proposal container runs `upkeep preview`
   with a read token, Renovate full dry run and no Kubernetes credentials.
   Verify lookup coverage, token scope, protected branch rules, mounted
   volumes, probe reachability and journal initialization. Allow 1 GiB of
   requested memory per proposal job and a 2 GiB limit for Renovate and its
   package manager. Check available scratch space and concurrent job capacity.
2. On an isolated test repository and cluster, set propose to true. Check the
   actual PR author and signed commit, trigger passing and failing CI, and
   inspect coordinator logs. Renovate runs hourly, with at most two new PRs
   per hour and five open per repository. Releases are eligible on the first scan
   that discovers them. The proposer receives one scoped
   installation token on a memory volume. Only its init container mounts
   the signing key. Repository Renovate settings and package scripts are ignored.
   Renovate does not post commit statuses.
   GitHub Actions owns the required gate.
3. Rehearse enableMerges. Test recovery separately for targets that support it. Confirm deployment
   health and the failure path, including a failed recovery gate and a
   process restart after a merge. Require operator approval before applying
   any write setting to production. Changing a CronJob only affects new jobs.
   Suspend jobs, stop running pods and revoke the installation for an emergency stop.

## Read the preview

The preview writes one JSON line per candidate branch and a final summary.
Each line lists dependency names, versions, input paths and any proposed file
paths. Keep these records private. The preview discards raw debug logs,
command output and file contents. A malformed or unfinished run fails the job.

| Status | Meaning |
| --- | --- |
| `would-propose` | Renovate prepared files. The live queue still applies PR limits. |
| `blocked` | Renovate reported an artifact error such as a failed lockfile update. |
| `held` | No commit was prepared. |

Every preview says `ci: not-run`. A successful simulation cannot establish
application compatibility. Look at the summary warning count before relying on
coverage. The preview is advisory and never authorizes a merge. In write mode
Renovate can still raise a manifest-only PR after a package manager error.
Projects should enforce clean installs, lockfile consistency, builds and their
own behavioral tests in the required gate.

Renovate resolves artifacts with the native Go and npm tools. The shared
rules group related Kubernetes Go module releases, React and React DOM with
their types, and major ESLint peer updates. Independent Go pseudo-versions
and non-major ESLint fixes keep their own branches. Unresolved constraints
remain visible on the next scan. Upkeep does not change application code,
force peer resolution or weaken tests.

## What can advance

Generated bundles under `kubernetes/management/providers` and
`kubernetes/management/cert-manager` require coordinated upgrades and stay
out of proposals. For mapped targets the coordinator leaves unrelated YAML
in manual review without downloading it, including large generated bundles.

Workflow files, generated release snapshots, inline override managers,
repository-owned GHCR images and K3s are excluded from proposals. Keep Flux
image promotion in charge of application releases. Renovate automerge is off.

The coordinator checks the first 100 open PRs on the selected base every
two minutes while idle in continuous mode. Only an App-owned same-repository branch under mp/upkeep/
with a verified bot proposal, current base, clean merge state and one
successful upgrade-gate from GitHub Actions on the same head may advance.
It reads the file list from that immutable commit and inspects complete blobs.
A failed, missing, skipped, pending, stale or ambiguous check blocks the PR.
The next poll can observe a rerun or a new head. The coordinator checks the
gate again immediately before merging.

The default scope remains a single digest-pinned patch increase for one
Deployment container without a PVC or Flux image policy marker. A Deployment
without a PVC can still depend on external state. Restrict write mode to
repositories where reverting a change is safe.

Set `ciDriven: true` on a target to also consider the following changes.
This setting alone grants no write access. Rehearse with all three write
switches off. No component inventory is needed.

- A Go module update with its go.sum, or a toolchain-only go.mod edit.
- An npm package-lock.json update, optionally with matching dependency
  versions in package.json. Script changes stay in review.
- Chart version edits in one Flux HelmRelease YAML file.
- In a mapped delivery directory, an increase to a numeric Node, Go or
  Python base tag in a Dockerfile. The image name, distribution, stage name
  and other instructions must stay unchanged. Node can include a matching
  `@types/node` dev dependency and registry lockfile in the same PR.

Other changes, including added or deleted files, stay in review. The project
owns compatibility and the content of its required check. A green check only
covers the behaviors the project tests.

Before merging, the existing deployment and probes must be healthy. The
coordinator records intent before a SHA-guarded squash merge, checks the
resulting tree and parent, waits for all matching Flux reconciliations at
that revision and observes the probes for 30 minutes. Deployment image
changes also require an unambiguous owner, exact live image and ready replicas.
For the additional CI-driven changes every configured HTTPS probe must return
the deployed Git SHA in the X-Upkeep-Revision response header, first for the
base and then the merged revision. This prevents a healthy previous build
from confirming a new rollout. Use a project-owned deployment check that
reports what is actually serving. If that evidence is unavailable, promotion
stays blocked. A gap over three minutes restarts observation. Concurrent
changes stop the queue.

## Verify a CronJob image update

For a CI-driven target without probes or automatic recovery, list each
third-party CronJob image under `cronJobs`. This can coexist with application
deliveries. Wait until the repository queue is idle before changing targets.

```yaml
cronJobs:
  - manifest: k8s/collector/db-backup-lifecycle-cronjob.yaml
    namespace: bitbot
    name: timescaledb-backup-lifecycle
    container: lifecycle
    image: amazon/aws-cli
```

Only an increase between stable X.Y.Z tags within the same major is eligible.
Upkeep checks the entire single-document manifest and allows only the configured
image token to change. Stale proposals for this path can refresh after a green
gate. The new head must pass CI against the current base.

The coordinator gets read access to the named CronJob. Before merging and
throughout the 30-minute observation window it checks Flux ownership and
revision, the live template image, suspension, active jobs and success of
the latest scheduled run. It never starts a Job. Verification confirms the
template rollout. The new image first executes at the next scheduled run.

## Verify an image built after merge

For applications with a separate delivery commit, replace the target's
HTTPS probes with delivery settings. These connect a directory to its
publisher and running workloads. Package discovery still uses the repository.
Source builds are limited to the configured delivery directories.

```yaml
targets:
  - repository: example/service
    branch: main
    namespace: gitops
    source: service
    ciDriven: true
    deliveries:
      - directory: web
        workflow: build.yaml
        image: ghcr.io/example/service/web
        manifests: [deploy/web.yaml]
        namespace: apps
        deployments: {web: app}
        automation: service-images
        policy: web
```

The trusted push workflow must publish one image for the merged SHA. Upload
one artifact named `upkeep-image-<64 lowercase hex characters>` in that run.
Use the pushed OCI digest without the sha256 prefix. For instance, after a
build-push step with id `image`, add these steps to the publisher.

```yaml
- id: receipt
  env:
    DIGEST: ${{ steps.image.outputs.digest }}
  run: |
    [[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]
    echo "name=upkeep-image-${DIGEST#sha256:}" >> "$GITHUB_OUTPUT"
    printf '%s\n' "$DIGEST" > "$RUNNER_TEMP/digest.txt"
- uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9
  with:
    name: ${{ steps.receipt.outputs.name }}
    path: ${{ runner.temp }}/digest.txt
    if-no-files-found: error
```

With automation and policy configured, Flux must write one child commit
changing only the listed image tags to `<timestamp>-<seven character SHA>`.
The ImageUpdateAutomation must report that commit and policy. Omit both
fields for a single digest-pinned manifest. Upkeep opens a signed digest PR
under `mp/upkeep-deploy/` and waits for its own upgrade-gate before squash
merging. Both modes require the image on its own YAML line.

Deployment keys map to container names. Pods must carry the label
`app=<deployment name>`. Give the application a readiness probe. Every
replica must be ready and report the published image ID as `repository@sha256:…`.
An optional `apiService` must also report Available. The chart grants pod
listing in those namespaces and read access to named workloads and controllers.
The hour allowed for publication and promotion is separate from the 30-minute
health window. A failed build, rejected digest gate or unexpected writeback
freezes the queue. Automatic recovery is incompatible with image delivery.

Start with enableMerges disabled. Use `onlyPR` on a target to restrict
processing to one PR and `observeOnly: true` to skip another target in
write mode. Wait for verified before changing an active target. Repositories
take turns after a successful rollout. Within each, repairs take priority,
followed by the oldest eligible PR.

## Status notifications

Coordinator logs contain JSON transitions keyed by repository, PR, head,
outcome and merge mode. The journal remembers the latest outcome for up to
30 days so an unchanged failure does not alert every minute. A green rerun
or a new revision is evaluated immediately on the next poll.

For optional best-effort HTTPS POST delivery, set `notificationSecret` to
the name of a Secret containing the destination in key `url`. Only the
coordinator reads it. Delivery includes the repository, PR, head, status,
UTC timestamp and dryRun flag. It excludes routine pending and observing
events. The endpoint must accept JSON without redirects. Failed delivery
logs a warning. A restart can repeat delivery before state is saved.
Leave the setting empty for local logs only. Preview jobs never call this
endpoint, and a dry run with no open PRs has no CI events. Discovery alerts
can be configured independently from the scanner's output.

## Respond to a freeze

After sustained failure the journal quarantines the candidate. Missing
telemetry, unexpected history and ambiguous merge results require operator
review. With recovery enabled, an unhealthy rollout can open a corrective
PR restoring the prior tree only while the failed commit is still the tip.
The same CI gate must pass. Recovery times out after one hour. A successful
recovery is observed for another 30 minutes and leaves the circuit open.

Suspend the coordinator, retain a copy of state.json and inspect the active
PR, branch history, Flux revisions and workload health. Resolve any pending
merge or rollback before clearing Active and Frozen under review. Preserve
Version and Quarantine. An absent journal refuses merge mode. Recover the
existing volume before resuming. Never run two independent journals for the
same production environment.

## PRs without cluster access

For a standalone installation use a restricted namespace, the App Secret from
the registration step and an image you built and pushed. This example omits
the coordinator, journal, cluster roles and deployment probes. The source and
namespace identify the target for the chart. The jobs fetch from GitHub.

```yaml
# proposals.yaml
enabled: true
proposalsOnly: true
propose: false
proposalSchedule: "17 * * * *"
appSecret: upkeep-app
targets:
  - repository: example/service
    branch: main
    source: service
    namespace: flux-system
```

```sh
helm template updates charts/automation -n updates -f proposals.yaml \
  --set-string image="$IMAGE_WITH_DIGEST" > proposals-rendered.yaml
kubectl apply --dry-run=server -f proposals-rendered.yaml
```

Review and apply the rendered file through your deployment system. With
`propose: false`, inspect the read-only preview logs. To open real PRs, set
`propose: true` and keep `proposalsOnly: true`. Your repository should enforce
an Actions check named `upgrade-gate`. Its tests determine compatibility.
To disable all GitHub writes, switch back to preview with `repairMode: "off"`
and stop any already-running proposal jobs.

## Repair a failed Go update

When proposals are enabled, choose one of the following settings.

| repairMode | Effect |
| --- | --- |
| `"off"` | No repair pass. The default. |
| `preview` | Analyze failures and resolve proposed files in scratch space. Normal dependency PRs still run. |
| `propose` | Also append at most one coordinated repair commit to an eligible PR for another CI run. |

The repair pass reads up to 100 open PRs targeting main. It requires a failed
GitHub Actions gate on the exact head, a matching compiler annotation from
that suite and a single verified App commit based on current main. It only
repairs indirect Go upgrades touching an existing go.mod and go.sum together.
Unrelated failures, ambiguous diagnostics, forks, manual edits, replacements
and unsupported projects stay in review. The resolver supports small Go
modules with at most 60 regular source files and 4 MiB of Go source. It reads
the immutable base, uses the public Go proxy and checksum database and
disables VCS fallback, toolchain downloads and workspace mode. Avoid enabling
this for private modules whose names cannot be disclosed to a registry.

Upkeep uses `go mod graph` to identify consumers and selects stable patch or
minor updates discovered for the same manifest as soon as they are published.
Repair candidates need a valid release timestamp no later than the current time.
Upkeep starts from the base requirements and runs `go mod tidy`.
Go may select an intermediate upgrade instead of the newest broken pin.
Only an increase over the base version qualifies. Project tests run in CI.

The `upkeep-repair` label reserves one attempt and tells Renovate to leave
the branch alone. The commit specifies the expected head SHA. If that commit
fails, inspect the branch and label before retrying manually. A failed
second gate produces `exhausted`. The coordinator can accept a signed repair with
the expected subject on a verified proposal changing only go.mod and go.sum.
If the base moved without changing those files, it can request one branch
update in merge mode. It checks both parents and file contents after refresh
and requires a fresh successful gate. Other histories require manual review. No repair command merges, closes a PR or changes project code.

For custom runners, set `UPKEEP_REPAIR` on both init and proposal containers.
The init step writes its bot identity beside the token. Run `upkeep propose`
to combine proposal and repair, or pipe the filtered lookup JSON lines from
one completed run to `upkeep repair`. Only `UPKEEP_PROPOSE=true` together with
`UPKEEP_REPAIR=propose` authorizes repair writes. Consume the JSON status rows
(`would-repair`, `repaired`, `review`, `exhausted`, `error`) for notifications.
An error can mean missing permissions, a stale head or a failed resolver.
Review a labeled PR before removing the label. Never send raw Renovate debug
logs to an alert endpoint.
