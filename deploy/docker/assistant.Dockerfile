# Build stage: the same official Go image, pinned to the same exact patch release, as the orchestrator.
FROM golang:1.27.4 AS build
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src/assistant

# Dependencies first so this layer is cached until go.mod or go.sum change.
COPY assistant/go.mod assistant/go.sum ./
RUN go mod download

COPY assistant/ ./
# The docs are embedded by internal/docs; they are copied from the same source the assistant Makefile's docs target reads.
COPY ["Yumdrake Docs/", "/src/Yumdrake Docs/"]
RUN mkdir -p internal/docs/content \
    && cp "../Yumdrake Docs"/how-to/*.md internal/docs/content/ \
    && for page in yaml-reference concepts troubleshooting faq; do cp "../Yumdrake Docs/$page.md" internal/docs/content/ || exit 1; done

RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/rcss-labs/yumdrake/assistant/internal/version.Version=${VERSION} -X github.com/rcss-labs/yumdrake/assistant/internal/version.Commit=${COMMIT}" \
    -o /out/yumdrake-assistant ./cmd/yumdrake-assistant

# Final stage: the orchestrator's Debian 13 slim digest, so operators get a shell over ECS exec.
# ca-certificates is needed for the TLS calls to the model providers.
FROM debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 65532 nonroot \
    && useradd --uid 65532 --gid 65532 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin nonroot
COPY --from=build /out/yumdrake-assistant /yumdrake-assistant
USER 65532:65532
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/yumdrake-assistant","healthcheck"]
ENTRYPOINT ["/yumdrake-assistant"]
CMD ["serve"]
