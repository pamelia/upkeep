# Upkeep

Upkeep checks GitHub repositories on a schedule, prepares dependency PRs
with Renovate and uses your project’s CI to check compatibility. It covers
Go, npm, Bun, Cargo, GitHub Actions, Flux charts and container images.
[GitHub jobs](GITHUB.md) also support Python, Terraform and OpenTofu,
Compose, Helm, pnpm, Yarn, Nix and CUE or cuenv modules.

Opt in to [batch splitting](GITHUB.md#split-a-failing-batch),
[security policies](GITHUB.md#security-policy) or
[deployment and release checks](VERIFICATION.md) per repository.

| Mode | Writes to GitHub | What you get |
| --- | --- | --- |
| Inventory or lookup | None | Dependency files, version candidates and lookup warnings |
| Preview | None | A rehearsal of edits and lockfile generation |
| PR only | Bot branches and PRs | Real CI results, with optional Go dependency repairs |
| CI | Merges if separately enabled | Signed PRs gated by GitHub checks without cluster access |
| GitOps | Merges if separately enabled | Serialized Flux verification with optional recovery |

For GitHub Actions, Docker Compose, standalone Linux or Helm without Flux,
start with the [GitHub-only guide](GITHUB.md) and its [preview example](examples/github/targets.yaml).

Start with a [local inventory](#offline-inventory) or use the
[GitHub App guide](AUTOMATION.md) for private repositories and PRs. All
automation is opt-in. Keep installation keys, target lists and reports private.

## Quick start

Install Git, Docker, jq and the Go version in [go.mod](go.mod). Clone the
repository and scan a local checkout, such as Upkeep itself.

```sh
git clone https://github.com/pamelia/upkeep.git
cd upkeep
./discover.sh . | jq '.managers | keys'
```

For a stable release, check out a [published tag](https://github.com/pamelia/upkeep/releases)
before building. On a native Linux Docker host or Docker Desktop with a
matching CPU architecture, build from source without registry credentials for
Upkeep. To deploy, push the image to your registry and use its immutable digest.

```sh
CGO_ENABLED=0 GOOS=linux go build -trimpath -o upkeep .
docker build -t upkeep:local .
```

## Offline inventory

Install Docker and Go (see `go.mod`), then run

```sh
./discover.sh /path/to/checkout > /tmp/inventory.json
jq '.managers | map_values([.[].deps[]] | length)' /tmp/inventory.json
```

The first run downloads a pinned Renovate image. Extraction runs without
network access on a read-only archive of HEAD. It receives no Git history,
working tree edits, host credentials or cluster access. Use a trusted checkout.
Keep reports private since paths and dependency names can identify services.

## Check for updates

Build a Linux binary for the image architecture. For a native Docker host run

```sh
CGO_ENABLED=0 GOOS=linux go build -trimpath -o upkeep .
docker build -t upkeep:check .
./check.sh
```

To check a trusted repository, mount a clean archive. This mode queries public
registries and may disclose package names to them. It does not open PRs, push
commits or modify applications.

```sh
repo=/path/to/checkout
revision=$(git -C "$repo" rev-parse HEAD)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -m 755 "$work/source"
git -C "$repo" archive "$revision" | tar -xf - -C "$work/source"
docker run --rm --read-only --tmpfs /tmp:rw,size=1g --cap-drop ALL \
  --security-opt no-new-privileges -v "$work/source:/source:ro" \
  upkeep:check lookup /source "$revision"
```

Each JSON line identifies an available update, a skipped declaration or a
lookup warning. The final line counts checked, available, skipped and incomplete
declarations. Available counts declarations with candidates, including repeats
across files. A base and an overlay can both appear. These counts do not measure
running software or distinct vulnerabilities. Disabled Kubernetes API metadata
is excluded from the lookup totals.

Check the exit status and the summary. A partial lookup may still produce useful
results. Missing GitHub credentials, private images and rate limits can leave
checks incomplete. There is no automatic promotion. An incomplete result must
never authorize one.

## Scheduled discovery on Kubernetes

The Helm chart creates one hourly CronJob per named Flux GitRepository.
Use a dedicated namespace where only trusted administrators can create pods.
Pass the digest published by a successful main build and an existing registry
pull secret if the image is private. Keep these values in the deployment repo.

```yaml
# values.yaml
fluxNamespace: flux-system
sources: [example-platform, example-service]
schedule: "17 * * * *"
imagePullSecrets: [{name: registry-reader}]
```

```sh
helm template upkeep charts/upkeep -n discovery -f values.yaml \
  --set-string image="$IMAGE_WITH_DIGEST"
```

The init container gets a short-lived service account token. RBAC permits
only GET on the selected source objects. It requires a current Ready condition,
checks the SHA-1 revision in the artifact URL and verifies the SHA-256 digest
before extracting regular files. The archive limits are 32 MiB compressed,
128 MiB of file contents and fewer than 20,000 entries. Links are rejected.

The chart assumes the standard Flux source controller in the source namespace,
the `cluster.local` DNS suffix and artifact port 9090. Its ingress rule allows
job pods to reach that port. NetworkPolicy cannot restrict HTTP paths, so all
artifacts served by that controller must be within the same trust boundary.
The scanner mounts only the read-only checkout and temporary storage. It has no
Kubernetes token or Git credentials. Reports go to the scan container's logs.
A failed Job retries once. Each source retains two successes and three failures.

## Development

The repository wrapper downloads [cuenv](https://cuenv.dev/) 0.91.0 on Linux
(x86-64 or arm64) and Apple silicon. It verifies the SHA-256 digest on each
use. No global installation is needed.

The regular Upkeep image omits cuenv. With a release chart that includes
the scanned runner digest, set `cuenvPreflight: true` to [check affected
tasks before opening a PR](AUTOMATION.md#optional-cuenv-preflight).
Enable it on individual trusted targets or across a continuous installation.
Repositories that need extra tools can override the runner image.

```sh
./scripts/cuenv task fast    # Go vet, race tests and ShellCheck
./scripts/cuenv ci --all     # Same full upgrade-gate as GitHub Actions
```

Install Go as specified in `go.mod` and ShellCheck for the fast suite.
The full suite also requires Docker, jq, Helm, kubeconform and Trivy.
Run it from the repository root with a native Docker host. Discovery scans
committed HEAD. The image build uses the working tree and writes `./upkeep`.
Use `./scripts/cuenv task check --dry-run` to see the dependency graph.
The typed tasks in [env.cue](env.cue) share one Docker build across
integration and security checks. ShellCheck runs against declared inputs
and can reuse local results. The Docker and vulnerability checks run fresh.
The integration suite verifies a real Go version lookup and a two-source
schedule. GitHub Actions provisions the runner and handles publication and
releases separately with their own permissions.

The pinned Renovate image supplies Node.js without npm. The
Dockerfile copies npm from a pinned Node image to support lockfile updates.
The npm, Yarn and node-gyp dependencies on tar 7 use Renovate's bundled
tar 8 instead. npm reads package archives for bundled dependencies even
when only refreshing the lockfile. The build checks the pinned pacote
source before adapting its extraction call to the tar 8 input API. Recheck
the override and the bundled dependency fixture when updating either image.

## Optional automation

Use [continuous operation](AUTOMATION.md#continuous-operation) for one
Deployment with an internal scheduler, isolated repository workers and
SQLite dependency decisions. [Group updates](AUTOMATION.md#batch-dependency-updates)
by manifest or into one repository-wide PR with `batchMode`. Optional [queue maintenance](AUTOMATION.md#maintain-existing-prs)
handles stale or superseded proposals between scans. Continuous workers
[check Go modules and remember failed proposals](AUTOMATION.md#avoid-repeating-failed-updates)
before spending another CI run. [Independent promotions](AUTOMATION.md#independent-promotions)
let disjoint services roll out concurrently. Run `upkeep --help` for the continuous and
one-shot commands. CronJobs remain the default for existing installations.

See [GitHub App setup and rollout controls](AUTOMATION.md) for the separate
proposal and verification jobs. They are disabled by default. The discovery
chart never mounts an App credential.

The optional proposal job defaults to `upkeep preview`. It groups related
updates and reports simulated changes, lockfile errors and held versions as
JSON lines. It never runs project CI. For actual PRs the project's required
`upgrade-gate` decides compatibility. The coordinator supports opt-in
CI-driven dependency changes and status notifications per the runbook.


## Release process

Use Conventional Commits for squash merges. After checks and image publication
on main, release-please maintains a version PR with the changelog and both
chart versions. Review that PR and wait for the required check before merging.
The next successful main workflow publishes the GitHub release and version
tag. Container images are identified by commit SHA. A tag alone does not
deploy software into a cluster.

For forks, enable Actions and allow GitHub Actions to create pull requests
in the repository workflow settings. If a bot-created release PR has no check
run, dispatch the Check discovery workflow on its head branch. The dispatch
runs verification only. Do not waive branch protection.
