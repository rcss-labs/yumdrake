# Web stage: builds the React application from the lockfile.
FROM node:26.14.0-alpine3.24 AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
# The how-to and steps-and-blocks screens import every guide and the YAML reference (../../../Yumdrake Docs/... from
# web/src/docs); the JSON form keeps the space.
COPY ["Yumdrake Docs/how-to/", "/Yumdrake Docs/how-to/"]
COPY ["Yumdrake Docs/yaml-reference.md", "/Yumdrake Docs/yaml-reference.md"]
RUN npm run build

# Build stage: official Go image pinned to an exact patch release.
FROM golang:1.27.4 AS build
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src

# Dependencies first so this layer is cached until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Embedded by internal/webui; replaces whatever the context held.
COPY --from=web /web/dist/ ./internal/webui/dist/
# The build cache mount lets the images built in one session (orchestrator, runner) share compiled packages.
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/rcss-labs/yumdrake/internal/version.Version=${VERSION} -X github.com/rcss-labs/yumdrake/internal/version.Commit=${COMMIT}" \
    -o /out/yumdrake-orchestrator ./cmd/orchestrator
# The log archive directory is created here so the final stage needs no extra layer for it.
RUN mkdir -p /out/log-archive

# Final stage: Debian 13 slim (tag debian:trixie-20261123-slim), so operators get a shell over ECS exec.
FROM debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 65532 nonroot \
    && useradd --uid 65532 --gid 65532 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin nonroot
COPY --from=build /out/yumdrake-orchestrator /yumdrake-orchestrator
# Owned by the service user so a named volume mounted here inherits the ownership.
COPY --from=build --chown=65532:65532 /out/log-archive /var/lib/yumdrake/log-archive
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=3 CMD ["/yumdrake-orchestrator","healthcheck"]
ENTRYPOINT ["/yumdrake-orchestrator"]
