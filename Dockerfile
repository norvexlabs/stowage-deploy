# syntax=docker/dockerfile:1
# Every gate runs here: the host needs Docker and nothing else.
#   make check  → target checks   (gofmt, go vet, staticcheck, govulncheck, the hooks' test, go test -race
#                                   with the pinned OpenTofu on the path: the flow tests never skip)
#   make build  → target bin      (the binary exported to ./bin, only after green checks)
ARG GO_VERSION=1.27.5

FROM golang:${GO_VERSION}-bookworm AS base
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download && go mod verify
COPY . .

FROM base AS checks
ARG TOFU_VERSION
ARG TOFU_SHA_AMD64
ARG TOFU_SHA_ARM64
ARG TARGETARCH
# -race needs cgo; everything else builds static. -p 4 bounds the test binaries run at once.
# STOWAGE_DEPLOY_REQUIRE_TOFU makes a flow test fail, not skip, without tofu.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    case "$TARGETARCH" in amd64) sha="$TOFU_SHA_AMD64" ;; arm64) sha="$TOFU_SHA_ARM64" ;; *) echo "no OpenTofu pinned for $TARGETARCH" >&2; exit 1 ;; esac; \
    test -n "$TOFU_VERSION" && test -n "$sha"; \
    curl -fsSL "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${TARGETARCH}.tar.gz" -o /tmp/tofu.tgz; \
    echo "${sha}  /tmp/tofu.tgz" | sha256sum -c --quiet -; \
    tar -xzf /tmp/tofu.tgz -C /usr/local/bin tofu; \
    unformatted="$(gofmt -l .)"; \
    if [ -n "$unformatted" ]; then echo "gofmt needed:"; echo "$unformatted"; exit 1; fi; \
    go vet ./...; \
    go tool staticcheck ./...; \
    go tool govulncheck ./...; \
    bash test/hooks.sh; \
    STOWAGE_DEPLOY_REQUIRE_TOFU=1 CGO_ENABLED=1 go test -race -count=1 -p 4 ./...; \
    touch /checks.ok

FROM base AS build
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags "-s -w -buildid= -X main.version=${VERSION}" -o /out/stowage-deploy ./cmd/stowage-deploy
# No binary leaves this file without green checks.
COPY --from=checks /checks.ok /out/.checks.ok

FROM scratch AS bin
COPY --from=build /out/stowage-deploy /
