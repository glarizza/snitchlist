# ---- builder ----
FROM golang:1.26 AS builder
WORKDIR /src
# Build stamps (design doc ai-specs/20261212-snitchlist-versioning.md).
# Defaults are honest sentinels: an argument-less `docker build` reports
# "source (un-stamped)". `make docker-build` injects the real values and tags
# the image snitchlist:v$(VERSION) — the immutable artifact.
ARG VERSION=dev
ARG GITCOMMIT=unknown
ARG GITBRANCH=unknown
ARG BUILDDATE=
ARG BUILD=source
# buildx injects TARGETOS/TARGETARCH for cross-compiled images; a plain
# `docker build` leaves them empty and Go falls back to the host arch.
ARG TARGETOS
ARG TARGETARCH
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-} go build -trimpath \
    -ldflags="-s -w \
      -X github.com/glarizza/snitchlist/internal/version.Version=${VERSION} \
      -X github.com/glarizza/snitchlist/internal/version.GitCommit=${GITCOMMIT} \
      -X github.com/glarizza/snitchlist/internal/version.GitBranch=${GITBRANCH} \
      -X github.com/glarizza/snitchlist/internal/version.BuildDate=${BUILDDATE} \
      -X github.com/glarizza/snitchlist/internal/version.Build=${BUILD}" \
    -o /out/snitchlist ./cmd/snitchlist
# Stage the data dir for the runtime stage (distroless has no shell to RUN).
# /logs is staged the same way: the durable log copy (spec 20261215).
RUN mkdir -p /staged-data /logs && chown 65532:65532 /staged-data /logs

# ---- test stage (docker compose run test) ----
FROM golang:1.26 AS test
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
CMD ["go", "test", "-race", "./..."]

# ---- runtime ----
FROM gcr.io/distroless/static:nonroot
ARG VERSION=dev
ARG GITCOMMIT=unknown
LABEL org.opencontainers.image.title="SnitchList"
LABEL org.opencontainers.image.description="Self-hosted party game: quiz your house on who requested and who watched what."
LABEL org.opencontainers.image.source="https://github.com/glarizza/snitchlist"
LABEL org.opencontainers.image.licenses="MIT"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GITCOMMIT}"
COPY --from=builder /out/snitchlist /app
# Pre-create the data dir owned by nonroot (uid 65532): a fresh named
# volume inherits these permissions on first mount, so the container can
# actually create its SQLite file there. --chown is applied by buildkit at
# copy time (the builder-stage chown does not survive COPY).
COPY --from=builder --chown=65532:65532 /staged-data /data
# Durable log copy (spec 20261215): pre-created and owned so a named
# volume mounted at /logs starts writable by the runtime user.
COPY --from=builder --chown=65532:65532 /logs/ /logs/
VOLUME /data
EXPOSE 8080
ENV LISTEN_ADDR=:8080 DATA_DIR=/data
ENTRYPOINT ["/app"]