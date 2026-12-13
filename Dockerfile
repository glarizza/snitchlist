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
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w \
      -X github.com/glarizza/snitchlist/internal/version.Version=${VERSION} \
      -X github.com/glarizza/snitchlist/internal/version.GitCommit=${GITCOMMIT} \
      -X github.com/glarizza/snitchlist/internal/version.GitBranch=${GITBRANCH} \
      -X github.com/glarizza/snitchlist/internal/version.BuildDate=${BUILDDATE} \
      -X github.com/glarizza/snitchlist/internal/version.Build=${BUILD}" \
    -o /out/snitchlist ./cmd/snitchlist

# ---- test stage (docker compose run test) ----
FROM golang:1.26 AS test
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
CMD ["go", "test", "-race", "./..."]

# ---- runtime ----
FROM gcr.io/distroless/static:nonroot
COPY --from=builder /out/snitchlist /app
USER nonroot:nonroot
VOLUME /data
EXPOSE 8080
ENV LISTEN_ADDR=:8080 DATA_DIR=/data
ENTRYPOINT ["/app"]