# Upkeep

Upkeep inventories dependencies from a Git revision. Point it at a checkout to
discover versions without maintaining a component list.

## Run locally

Install Docker and Go (see `go.mod`), then run

```sh
./discover.sh /path/to/checkout > /tmp/inventory.json
jq '.managers | map_values([.[].deps[]] | length)' /tmp/inventory.json
```

The first run downloads the pinned Renovate image. The scanner runs without
network access on a read-only archive of HEAD. It receives no Git history,
working tree edits, host credentials or cluster access. Use a trusted checkout.
Keep the inventory private since paths and dependency names can identify services.

Output includes the commit, package managers, source paths, versions, digests
and skip reasons. Renovate handles standard manifests such as Go modules,
Dockerfiles, npm, Python requirements and GitHub Actions. Upkeep also enables
Flux and Kubernetes YAML discovery and recognizes tagged container images
in inline Kustomize JSON patches. Check the exit status before using a report.

This is an inventory of declarations. A base and an overlay can both appear.
The tool does not resolve the effective runtime version, query registries for
new releases, open PRs, merge changes or deploy anything.

## Design

Keep repository selection, credentials and environment configuration at the
deployment site. Derive update candidates from package managers, lockfiles
and rendered manifests. Use explicit dependency relationships such as Flux
`dependsOn` to order rollouts. Ambiguous ownership or missing verification
should block automatic promotion.

## Development

```sh
go vet ./...
go test -race ./...
shellcheck discover.sh
```
