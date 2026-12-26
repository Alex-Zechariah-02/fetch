# syntax=docker/dockerfile:1@sha256:4edf897a3ffa55b89f906fc8cc78afdb3f1834cc9c7083565e611a8a7d5fe99e

# The Fetch image: the shop's build and the demo, services and Accounts
# programs, run as a non-root user of its own. demo up -role fetch -programs /opt/fetch
# serves them over TLS that admits only the gateway's client certificate (the
# fetch folder of demo certs, mounted read-only); every run starts from seed
# in a temporary folder, so the root filesystem stays read-only.
# Base images are pinned by digest; the tags show which release each is.

FROM node:26.15.1-trixie-slim@sha256:4c639e467eb49f2898bf18c790355d70dbc50d4b179af2370e202e30e57d96bf AS shop
WORKDIR /src/client
COPY client/package.json client/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY e2e/package.json e2e/ports.ts e2e/topology.json /src/e2e/
COPY client/index.html client/tsconfig.json client/vite.config.ts ./
COPY client/src ./src
RUN npm run build

FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS programs
# The toolchain is go.mod's toolchain line, so the build never downloads one.
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/demo ./cmd/services ./cmd/accounts
COPY --from=shop /src/client/dist /out/shop

# Fetch runs as UID and GID 65531, which the base image does not name. The
# APIWard image runs as 65532: on a shared host, files owned by one and
# closed to others are out of the other container's reach even outside its
# own mounts.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329
ARG REVISION=""
LABEL org.opencontainers.image.title="Fetch" \
      org.opencontainers.image.description="Example shop and REST APIs for APIWard" \
      org.opencontainers.image.source="https://github.com/Alex-Zechariah-02/fetch" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.revision="${REVISION}"
COPY --from=programs /out /opt/fetch
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /licenses/
USER 65531:65531
EXPOSE 9501-9506
STOPSIGNAL SIGTERM
# Ten-second probes and three retries flag a stopped listener in about half a minute.
# A local probe needs far less than 5 s; a slow first start gets 30 s before failures count.
# Probed every 10 s (every 2 s in the first 30 s, so a failed start shows early); a probe may take 5 s; three failures in a row, not one slow probe, mark it unhealthy.
HEALTHCHECK --interval=10s --timeout=5s --start-period=30s --start-interval=2s --retries=3 \
    CMD ["/opt/fetch/demo", "health"]
ENTRYPOINT ["/opt/fetch/demo"]
