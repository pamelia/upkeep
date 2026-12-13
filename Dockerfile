FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS toolchain
FROM ghcr.io/renovatebot/renovate:45.32.2@sha256:4947fcc4524d19633a8ba8f83429e9afa174b15b572b316b819900b645e41e69
# The pinned image also bundles tar 7 for Yarn and node-gyp. Use Renovate's
# patched copy for both consumers. Recheck this override on base image bumps.
USER root
RUN set -eu; cd /usr/local/renovate/node_modules/.pnpm; \
    test -d tar@8.1.3/node_modules/tar; \
    for link in */node_modules/tar; do \
      if [ "$(readlink "$link" || true)" = ../../tar@7.5.24/node_modules/tar ]; then \
        ln -sfn ../../tar@8.1.3/node_modules/tar "$link"; \
        node -e 'const t = require(process.argv[1]); if (!t.x || !t.c) process.exit(1)' "./$link"; \
      fi; \
    done; \
    rm -r tar@7.5.24
# Renovate runs go mod tidy for Go proposals with binarySource=global.
COPY --from=toolchain /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
USER 12021:12021
COPY renovate/*.js /opt/upkeep/
COPY upkeep /usr/local/bin/upkeep
ENTRYPOINT ["/usr/local/bin/upkeep"]
CMD []
