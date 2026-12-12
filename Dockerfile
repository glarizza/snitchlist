# ---- builder ----
FROM golang:1.26 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
    -o /out/seerr-guess-who ./cmd/seerr-guess-who

# ---- test stage (docker compose run test) ----
FROM golang:1.26 AS test
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
CMD ["go", "test", "-race", "./..."]

# ---- runtime ----
FROM gcr.io/distroless/static:nonroot
COPY --from=builder /out/seerr-guess-who /app
USER nonroot:nonroot
VOLUME /data
EXPOSE 8080
ENV LISTEN_ADDR=:8080 DATA_DIR=/data
ENTRYPOINT ["/app"]