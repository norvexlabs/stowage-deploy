# Docker is the only host requirement: every gate runs the Go toolchain in a container.
GO_VERSION ?= 1.27.5
VERSION    ?= $(shell sed -n 's/^## \[\([^]]*\)\].*/\1/p' CHANGELOG.md | head -n1)
# The OpenTofu the flow tests run, an archive per architecture (its checksum checked in the Dockerfile).
TOFU_VERSION := 1.13.9
TOFU_SHA_AMD64 := b34b327cc1ef07178207b6f2cd1f5276537d3e5b7be316500f6dac50d4c0a857
TOFU_SHA_ARM64 := 5dc196dde75b667e4806d358310ec96742774cd0993c54c1237efee5644b69b8
# Docker's own builder, not the one another project made current (BUILDER overrides it).
BUILDER    ?= default
BUILD      := DOCKER_BUILDKIT=1 docker buildx build --builder $(BUILDER) --build-arg GO_VERSION=$(GO_VERSION) --build-arg VERSION=$(VERSION) \
              --build-arg TOFU_VERSION=$(TOFU_VERSION) --build-arg TOFU_SHA_AMD64=$(TOFU_SHA_AMD64) --build-arg TOFU_SHA_ARM64=$(TOFU_SHA_ARM64)
# Module and build caches persist on the host disk, owned by the caller.
GOCACHE_DIR ?= $(HOME)/.cache/stowage-deploy-go
DOCKER_GO  := docker run --rm --memory 4g -u $(shell id -u):$(shell id -g) -e HOME=/tmp -e GOCACHE=/cache/build \
              -e GOMODCACHE=/cache/mod -e GOFLAGS=-trimpath -v $(GOCACHE_DIR):/cache -v $(CURDIR):/src -w /src
GO         := $(DOCKER_GO) golang:$(GO_VERSION)-bookworm

.PHONY: all check build release-check test stack-sync hooks-test fmt tidy shell hooks clean

all: check build

$(GOCACHE_DIR):
	mkdir -p $@

check:            ## GATE: gofmt + vet + staticcheck + govulncheck + the hooks' test + race tests with the pinned OpenTofu
	$(BUILD) --target checks .

build:            ## ./bin/stowage-deploy (only after green checks)
	$(BUILD) --target bin --output type=local,dest=bin .

# GoReleaser's image, pinned by digest; its go command runs the Go of GO_VERSION (GOTOOLCHAIN).
GORELEASER := docker.io/goreleaser/goreleaser:v2.19.0@sha256:b62e651c2fd9e7b1c94133a4e5d131187649e45aeeca137fbf4940f0f654ad08

release-check: | $(GOCACHE_DIR)    ## .goreleaser.yml checked, a snapshot release made in dist/: archives and checksums (unsigned, unpublished)
	$(DOCKER_GO) -e GOTOOLCHAIN=go$(GO_VERSION) --entrypoint sh $(GORELEASER) -c \
	  'git config --global --add safe.directory /src && goreleaser check && goreleaser release --snapshot --clean --skip=sign,publish --parallelism 2'
	# Each binary built is audited as a release of a Stowage project is: it keeps its symbol table
	# (go tool nm names its main.main: a stripped Mach-O still lists its dynamic imports), by which
	# govulncheck tells the code it links, and govulncheck in binary mode
	# refuses one linking a known vulnerable function (exit 3).
	$(GO) sh -c 'set -e; n=0; for b in dist/*/stowage-deploy*; do go tool nm "$$b" | grep " T main.main$$" > /dev/null || { echo "$$b: no Go symbol table"; exit 1; }; echo "govulncheck $$b"; go tool govulncheck -mode binary "$$b"; n=$$((n+1)); done; test $$n -gt 0'

test: | $(GOCACHE_DIR)             ## fast loop: the tests without the race detector (the flow tests skip without tofu); never the gate
	$(GO) go test -count=1 -p 4 ./...

stack-sync:       ## the machine objects the tests read, compared with a Stowage checkout (STOWAGE_DIR, default ../stowage); prints PASS
	sh test/stack-sync.sh

hooks-test:       ## the hooks' branches (test/hooks.sh), on this machine; make check runs it too
	bash test/hooks.sh

fmt: | $(GOCACHE_DIR)              ## rewrite sources with gofmt
	$(GO) gofmt -w .

tidy: | $(GOCACHE_DIR)             ## refresh go.mod / go.sum
	$(GO) go mod tidy

shell: | $(GOCACHE_DIR)            ## a shell with the toolchain and the repo mounted
	$(DOCKER_GO) -it golang:$(GO_VERSION)-bookworm bash

hooks:            ## commit as the project identity, with the hooks that hold it
	git config core.hooksPath .githooks
	git config user.name "$$(sed 's/ <.*//' .githooks/identity)"
	git config user.email "$$(sed 's/.*<\(.*\)>/\1/' .githooks/identity)"

clean:
	rm -rf bin dist
