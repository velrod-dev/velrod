# syntax=docker/dockerfile:1

# Velrod's image: the velrod binary with the dashboard built into it, run as `velrod api` (the default), `velrod worker`
# or `velrod migrate up`. Base images are pinned by digest; Dependabot keeps them current.
#
#   docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=1.2.3 -t velrod .

# pnpm's own build, for the builder's platform like the Node image it's copied into
FROM --platform=$BUILDPLATFORM ghcr.io/pnpm/pnpm:12.26.0@sha256:a786cedd8eb12b4952d107fc1fd803b1f5dbd09bbe6b3ff324bdbabcb582e842 AS pnpm

# The dashboard's production build is the same for every platform, so it's built once, natively
FROM --platform=$BUILDPLATFORM node:26.14.0-trixie-slim@sha256:0266f6c9d930c7e62881a56f737231ea23fc02b0e96703da0784a09032f71389 AS dashboard
COPY --from=pnpm /opt/pnpm /opt/pnpm
RUN ln -s /opt/pnpm/pnpm /usr/local/bin/pnpm
WORKDIR /src
# Dependencies first, from the manifests and lockfile alone, so a source change doesn't install them again. pnpm checks
# the lockfile against its supply-chain policies with the registry's metadata, so it installs online.
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY apps/dashboard/package.json ./apps/dashboard/
RUN --mount=type=cache,id=pnpm-store,target=/var/cache/pnpm \
    --mount=type=cache,id=pnpm-metadata,target=/root/.cache/pnpm \
    pnpm install --frozen-lockfile --store-dir /var/cache/pnpm --filter @velrod/dashboard
COPY apps/dashboard ./apps/dashboard
RUN pnpm --dir apps/dashboard exec vite build

# The server, cross-compiled on the builder's platform for the target's: Go needs no emulation for that
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS server
# The Go version go.mod names, never one downloaded in its place, and a static binary
ENV GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0
WORKDIR /src/apps/server
COPY apps/server/go.mod apps/server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY apps/server ./
COPY --from=dashboard /src/apps/dashboard/dist ./internal/web/dashboard/
ARG TARGETOS TARGETARCH
# The release, like 1.2.3; without one, velrod version says dev
ARG VERSION
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/velrod-dev/velrod/apps/server/internal/cli.version=${VERSION}" \
      -o /out/velrod ./cmd/velrod

# No shell or package manager: the binary, CA certificates for Postgres over TLS, and a user that isn't root
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --link --from=server /out/velrod /velrod
USER nonroot:nonroot
ENV VELROD_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["/velrod"]
CMD ["api"]
LABEL org.opencontainers.image.title="Velrod" \
      org.opencontainers.image.description="Self-hosted platform for creating and managing Kubernetes clusters on your own servers" \
      org.opencontainers.image.source="https://github.com/velrod-dev/velrod" \
      org.opencontainers.image.licenses="Apache-2.0"
