# Build stage: official Go image pinned to an exact patch release.
FROM golang:1.27.4 AS build
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src

# Dependencies first so this layer is cached until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# The build cache mount lets the images built in one session (orchestrator, runner) share compiled packages.
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/rcss-labs/yumdrake/internal/version.Version=${VERSION} -X github.com/rcss-labs/yumdrake/internal/version.Commit=${COMMIT}" \
    -o /out/yumdrake-runner ./cmd/runner
# The artifact directory is created here so the final stage needs no extra layer for it.
RUN mkdir -p /out/artifacts

# Final stage: Debian 13 slim (tag debian:trixie-20261123-slim), so operators get a shell over ECS exec.
FROM debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 65532 nonroot \
    && useradd --uid 65532 --gid 65532 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin nonroot
COPY --from=build /out/yumdrake-runner /yumdrake-runner
# Owned by the service user so a named volume mounted here inherits the ownership.
COPY --from=build --chown=65532:65532 /out/artifacts /var/lib/yumdrake/artifacts
# /tmp is where s3-publish unpacks and archives; on ECS it is a task volume (the root file system is
# read-only). Declaring it a volume makes Fargate copy this directory's mode (1777) to that volume,
# which otherwise starts out root-owned 0755 and unwritable for the service user.
RUN chmod 1777 /tmp
VOLUME ["/tmp"]
USER 65532:65532
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=3 CMD ["/yumdrake-runner","healthcheck"]
ENTRYPOINT ["/yumdrake-runner"]
