# Builds the macOS binaries on Linux and exports them, run from the root of the repository:
# docker buildx build -f .github/darwin.Dockerfile --build-arg APP_VERSION=<version> --output release .
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS builder

WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends clang lld && rm -rf /var/lib/apt/lists/*

# Copy go.mod and go.sum first for dependency caching
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY ./cmd ./cmd
COPY ./internal ./internal
COPY ./pkg ./pkg

# go-sqlite3 needs cgo, so clang and lld build against the Apple SDK of the osxcross image,
# macOS 13 is the oldest one that Go supports
ARG APP_VERSION=main
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=bind,from=crazymax/osxcross:26.5-r1-debian,source=/osxcross/SDK,target=/sdk \
    build() { \
        CGO_ENABLED=1 GOOS=darwin GOARCH="$1" \
        CC="clang -target $2-apple-macos13.0 -isysroot $(echo /sdk/MacOSX*.sdk)" \
        CGO_LDFLAGS="-O2 -g -fuse-ld=lld" \
        go build -trimpath -ldflags="-s -w -X main.appVersion=${APP_VERSION}" -o "/out/morodb-darwin-$1" ./cmd/client; \
    }; \
    build amd64 x86_64 & amd64=$!; \
    build arm64 arm64 & arm64=$!; \
    wait $amd64 && wait $arm64

# only the binaries, for --output
FROM scratch

COPY --from=builder /out /
