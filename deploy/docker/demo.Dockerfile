# The demo helper (cmd/yumdrake-demo): a fake GitHub with sample data, and the
# seeding of a fresh Yumdrake. A development tool: it is built only by
# deploy/compose/compose.demo.yaml and is never part of the product images.

# Build stage: official Go image pinned to an exact patch release.
FROM golang:1.27.4 AS build
WORKDIR /src

# Dependencies first so this layer is cached until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# The build cache mount lets the images built in one session (orchestrator, runner) share compiled packages.
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -o /out/yumdrake-demo ./cmd/yumdrake-demo
# The directory the helper writes the runner's run-code settings to; made here so a named volume mounted on it
# inherits the owner (the final image has no shell).
RUN mkdir -p /out/run-code

# Final stage: distroless static, nonroot (tag gcr.io/distroless/static-debian13:nonroot).
FROM gcr.io/distroless/static-debian13@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/yumdrake-demo /yumdrake-demo
COPY deploy/compose/demo/ /demo/
COPY --from=build --chown=65532:65532 /out/run-code /run-code
USER 65532:65532
HEALTHCHECK --interval=5s --timeout=3s --start-period=20s --retries=30 CMD ["/yumdrake-demo","healthcheck"]
ENTRYPOINT ["/yumdrake-demo"]
