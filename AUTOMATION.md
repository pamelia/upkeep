# Optional GitHub App automation

Discovery works independently. The automation chart renders no resources by
default. Install it separately in a restricted namespace after reviewing the
App and the repository trust boundary. Keep the signing key out of the
discovery jobs. Use one coordinator and one persistent journal across all
repositories sharing a production environment.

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

1. With only enabled set, per-repository jobs use read tokens and Renovate
   full dry run. Verify lookup coverage, token scope, protected branch
   rules, mounted volumes, probe reachability and journal initialization.
   For a new branch, a full dry run can stop at the proposed commit without
   logging a PR. Check that the proposed files include expected lockfile
   changes. A successful process exit alone can hide artifact errors.
   Inspect debug output only in a trusted environment. It can contain
   private source files. Each proposal job requests 1 GiB of memory with
   a 2 GiB limit for Renovate and its child processes. Check capacity for
   simultaneous jobs and measure scratch space on representative repositories.
   A peer dependency conflict can produce a manifest-only PR. Leave it for
   review and resolve the conflicting constraints before merging.
2. On an isolated test repository and cluster, set propose to true. Check the
   actual PR author and signed commit, trigger passing and failing CI, and
   inspect coordinator logs. Renovate runs hourly, with at most two new PRs
   per hour and five open per repository. It requests a 48-hour minimum
   release age where metadata permits. The proposer receives one scoped
   installation token on a memory volume. Only its init container mounts
   the signing key. Repository Renovate settings and package scripts are ignored.
   Go toolchain directives can reach manual review without a timestamp
   because the stable Go download feed omits release dates. Module updates
   still require timestamps. Renovate does not post commit statuses.
   GitHub Actions owns the required gate.
3. Rehearse enableMerges, then enableRecovery there. Confirm deployment
   health and the failure path, including a failed recovery gate and a
   process restart after a merge. Require operator approval before applying
   any write setting to production. Changing a CronJob only affects new jobs.
   Suspend jobs, stop running pods and revoke the installation for an emergency stop.

## What can advance

Proposals can include Helm releases, Go toolchains, modules and container
images. Workflow files, generated release snapshots, inline override managers,
repository-owned GHCR images and K3s are excluded from proposals. Keep Flux
image promotion in charge of application releases. Renovate automerge is off.

The coordinator checks the first 100 open PRs on the selected base every
minute while idle. Only an App-owned same-repository branch under mp/upkeep/
with a single verified bot commit, current base, clean merge state and one
successful upgrade-gate from GitHub Actions on the same head may advance.
It compares complete file contents. The initial automatic path permits a
single digest-pinned patch increase for one Deployment container without a
PVC or Flux image policy marker. Chart changes, Go builds, migrations and
other changes stay in human review. A Deployment without a PVC can still
depend on external state. Restrict write mode to repositories where reverting
such an image is safe and the probes cover its behavior.

Before merge the existing deployment and probes must be healthy. The
coordinator records intent before a SHA-guarded squash merge. It checks
the resulting tree and parent, waits for all matching Flux reconciliations
at that revision, finds the owner through inventory and verifies the live
image, generation, replica counts and HTTPS probes for 30 minutes. A gap
over three minutes restarts observation. Concurrent changes stop the queue.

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
