# -------------------------------
# Stage 1: Build
# -------------------------------
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder

WORKDIR /app

# Copy go.mod and go.sum first for dependency caching
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# C cross compiler for cgo, only when the target architecture is not the one of the machine
ARG BUILDARCH TARGETARCH
RUN if [ "$BUILDARCH" != "$TARGETARCH" ]; then \
        case "$TARGETARCH" in \
            amd64) packages="gcc-x86-64-linux-gnu libc6-dev-amd64-cross" ;; \
            arm64) packages="gcc-aarch64-linux-gnu libc6-dev-arm64-cross" ;; \
            *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
        esac; \
        apt-get update && apt-get install -y --no-install-recommends $packages && rm -rf /var/lib/apt/lists/*; \
    fi

COPY ./cmd/client/http ./cmd/client/http
COPY ./cmd/client/grpc ./cmd/client/grpc
COPY ./cmd/client/listing ./cmd/client/listing
COPY ./cmd/client/config.go ./cmd/client/config.go
COPY ./cmd/client/logs.go ./cmd/client/logs.go
COPY ./cmd/client/main.go ./cmd/client/main.go
COPY ./cmd/client/maintenance.go ./cmd/client/maintenance.go
COPY ./cmd/client/metrics.go ./cmd/client/metrics.go
COPY ./cmd/client/tracing.go ./cmd/client/tracing.go

COPY ./internal ./internal
COPY ./pkg ./pkg

# go-sqlite3 needs cgo, so the binary is dynamically linked against glibc,
# the build cache keeps the compiled SQLite C sources between builds
ARG APP_VERSION=main
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    case "$TARGETARCH" in \
        amd64) export CC=x86_64-linux-gnu-gcc ;; \
        arm64) export CC=aarch64-linux-gnu-gcc ;; \
    esac; \
    CGO_ENABLED=1 GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w -X main.appVersion=${APP_VERSION}" -o main ./cmd/client

# -------------------------------
# Stage 2: Runtime
# -------------------------------
FROM gcr.io/distroless/base-debian13

WORKDIR /app

COPY --from=builder /app/main .

# HTTP and gRPC
EXPOSE 8080 50051

ENTRYPOINT ["/app/main"]
