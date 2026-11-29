# HookFlow Multi-Stage Portable OCI Dockerfile (Phase 14 — Batch 5)
# Builds statically linked, non-root Distroless images with zero shell or package manager.
# Targets:
#   docker build --target api -t hookflow-api:local .
#   docker build --target worker -t hookflow-worker:local .
#   docker build --target outbox-publisher -t hookflow-publisher:local .
#   docker build --target cli -t hookflow-cli:local .

ARG GO_VERSION=1.27.4

FROM golang:${GO_VERSION} AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src

# Download dependencies first for layer caching.
COPY go.mod go.sum ./
COPY sdk/go/go.mod ./sdk/go/
RUN GOTOOLCHAIN=local GOWORK=off go mod download

COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
COPY sdk/go ./sdk/go

RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/outbox-publisher ./cmd/outbox-publisher && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/broker-bootstrap ./cmd/broker-bootstrap && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/apikey ./cmd/apikey && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/kek-audit ./cmd/kek-audit && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/kek-rewrap ./cmd/kek-rewrap && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOTOOLCHAIN=local GOWORK=off \
      go build -trimpath -ldflags="-s -w" -o /out/retention-purge ./cmd/retention-purge

FROM gcr.io/distroless/static-debian12:nonroot AS api
USER 65532:65532
COPY --from=builder /out/api /usr/local/bin/hookflow-api
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/hookflow-api"]

FROM gcr.io/distroless/static-debian12:nonroot AS worker
USER 65532:65532
COPY --from=builder /out/worker /usr/local/bin/hookflow-worker
EXPOSE 9090
ENTRYPOINT ["/usr/local/bin/hookflow-worker"]

FROM gcr.io/distroless/static-debian12:nonroot AS outbox-publisher
USER 65532:65532
COPY --from=builder /out/outbox-publisher /usr/local/bin/hookflow-outbox-publisher
EXPOSE 9090
ENTRYPOINT ["/usr/local/bin/hookflow-outbox-publisher"]

FROM gcr.io/distroless/static-debian12:nonroot AS cli
USER 65532:65532
COPY --from=builder /out/migrate /usr/local/bin/hookflow-migrate
COPY --from=builder /out/broker-bootstrap /usr/local/bin/hookflow-broker-bootstrap
COPY --from=builder /out/apikey /usr/local/bin/hookflow-apikey
COPY --from=builder /out/kek-audit /usr/local/bin/hookflow-kek-audit
COPY --from=builder /out/kek-rewrap /usr/local/bin/hookflow-kek-rewrap
COPY --from=builder /out/retention-purge /usr/local/bin/hookflow-retention-purge
ENTRYPOINT ["/usr/local/bin/hookflow-migrate"]
