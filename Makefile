VERSION ?= 0.2.1
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILT   ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
MODULE  := github.com/RandomEnch/22frp-node

LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.BuildTime=$(BUILT)

GO ?= go

.PHONY: all build test vet race tidy linux-amd64 linux-arm64 package onboarding frps frp-test-bins clean

all: test build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/22frp-node ./cmd/22frp-node

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

linux-amd64:
	@mkdir -p dist/22frp-node_$(VERSION)_linux_amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' \
		-o dist/22frp-node_$(VERSION)_linux_amd64/22frp-node ./cmd/22frp-node

linux-arm64:
	@mkdir -p dist/22frp-node_$(VERSION)_linux_arm64
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' \
		-o dist/22frp-node_$(VERSION)_linux_arm64/22frp-node ./cmd/22frp-node

frps:
	GO="$(GO)" bash deploy/build-frps.sh

# Build the Linux integration-test client and run tests for the patched FRP source.
frp-test-bins:
	GO="$(GO)" bash deploy/build-frps.sh --test

package: linux-amd64 linux-arm64 frps
	@set -eu; for arch in amd64 arm64; do \
		dir=dist/22frp-node_$(VERSION)_linux_$$arch; \
		cp deploy/22frp-node.service deploy/node.sh dist/LICENSE.frp $$dir/; \
		install -m 755 dist/frps_$$arch $$dir/frps; \
		tar -C $$dir -czf $$dir.tar.gz 22frp-node frps LICENSE.frp 22frp-node.service node.sh; \
		( cd dist && sha256sum $$(basename $$dir).tar.gz > $$(basename $$dir).tar.gz.sha256 ); \
		echo "$$dir.tar.gz"; \
	done
	cp deploy/node.sh dist/

onboarding: package
	@set -eu; for arch in amd64 arm64; do \
		pkg=dist/22frp-node_$(VERSION)_linux_$$arch.tar.gz; \
		GO="$(GO)" bash deploy/build-onboard.sh --package "$$pkg" \
			--output "dist/22frp-node_$(VERSION)_linux_$$arch.run" \
			--arch "$$arch" --version "$(VERSION)"; \
	done

clean:
	rm -rf bin dist
