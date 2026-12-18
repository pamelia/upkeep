# Verify deployments and releases

Run `upkeep verify CONFIG SHA` in a trusted deployment job on the default
branch, after publishing or rolling out the revision. Supply the full
40-character commit SHA. A nonzero exit holds the gate. The command checks
once, so schedule it after your normal readiness wait. Install the Go binary
and required clients on the runner. Keep its credentials and configuration
separate from dependency PRs and the Renovate worker.

To prevent a second automatic merge until this revision is verified, add the
job name to a GitHub CI target.

```yaml
merge:
  enabled: true
  requiredChecks: [upgrade-gate]
  verificationChecks: [verify-production]
```

The check must report success from GitHub Actions on the live default branch
SHA, including on the first run and after manual pushes. Upkeep queries it
again just before merging. Missing, stale, duplicate or failed results block
further merges. Protect the workflow and runner. A failing check requires
operator intervention and leaves PR creation enabled.

## Deployment checks

Choose the entries that apply to your deployment. Replace the illustrative
image digests with pins from your trusted build. Each entry must pass.

```yaml
deployments:
  - backend: argocd
    namespace: argocd
    name: api
  - backend: kubernetes
    namespace: production
    name: api
    container: api
    image: ghcr.io/example/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  - backend: compose
    project: production
    file: /srv/api/compose.yaml
    name: api
    image: ghcr.io/example/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  - backend: systemd
    name: api.service
    healthURL: http://127.0.0.1:8080/health
```

| Backend | What verify reads | Optional deploy operation |
| --- | --- | --- |
| Argo CD | kubectl checks a single-source Application for Synced, Healthy and the exact revision. Any recorded operation must have succeeded. | argocd app sync at the requested revision. |
| Kubernetes | kubectl checks Deployment generation, all updated, ready and available replicas, the named container image and a pod template annotation called upkeep.revision. | Upkeep checks the named container exists, then uses a strategic merge patch with the observed resource version to update its image and the annotation together. |
| Docker Compose | docker compose ps and docker inspect check every returned service container for running and healthy status, the pinned image and an upkeep.revision label. Configure a healthcheck. | The resolved service must already specify the expected image and revision label. Compose pulls and starts that service with builds and dependencies disabled. |
| systemd | systemctl checks the active unit and an HTTP 200 response with an X-Upkeep-Revision header equal to the SHA. Use HTTPS or loopback HTTP. | Restart an existing service after staging the desired binary separately. |

For a job that also performs deployment, set `allowDeploy: true` on **every**
selected deployment and invoke `upkeep deploy CONFIG SHA`. This is a separate
write operation. Validate the Kubernetes context, Argo server, Docker daemon
and Compose file on the runner first. Treat these inputs as privileged.
The command checks release artifacts first if configured, applies entries in
order and retries pending health checks every five seconds within a shared
ten-minute deadline. It stops on error. Earlier changes can remain applied.
Use your existing recovery process for rollback. The Flux coordinator keeps
its own observation and recovery logic.

## Release verification

A release-only job needs just the release section. Generate this file from
trusted build outputs. Compute SHA-256 pins before uploading assets and pass
the resulting manifest to the verification job independently of the release.

```yaml
release:
  repository: example/api
  tag: v1.2.3
  assets:
    api-linux-amd64: sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    install.sh: sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
  imagePlatform: linux/amd64
  anonymousImages: true
  images:
    - ghcr.io/example/api@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
```

The GitHub release must be published and stable, with a lightweight or
single-level annotated tag pointing at the supplied commit. At least one asset
or image is required. Each selected asset must be uploaded, nonempty and at
most 2 GiB. Upkeep streams the bytes through SHA-256 and checks their size.
Binaries and installers are never run. Set `UPKEEP_RELEASE_TOKEN` to a
contents-read token for private releases. Asset redirects must point to an
HTTPS GitHub content host and receive no API token. Image checks use
`skopeo inspect`, comparing the digest and the org.opencontainers.image.revision
label. By default, the runner's platform and registry credentials apply.
Use `imagePlatform` to select and verify an explicit OS and architecture.
Use `anonymousImages: true` only when all selected images are public.
