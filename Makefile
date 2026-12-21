BIN := bin/
GOARCH := amd64
GOOS := linux
# When VERSION is set (e.g. by the Habitat plan) it is stamped into the binary.
# The module path includes /v4; with any other path -X silently does nothing.
VERSION ?=
LDFLAGS := $(if $(VERSION),-ldflags "-X github.com/chef/chef-load/v4/lib.VERSION=$(VERSION)")

# Release platforms for `make dist` (macOS is arm64 only).
PLATFORMS := linux/amd64 linux/arm64 darwin/arm64 windows/amd64 windows/arm64

bin:
	GO111MODULE=on CGO_ENABLED=0 GOARCH=$(GOARCH) GOOS=$(GOOS) go build $(LDFLAGS) -o $(BIN) ./

# Cross-compile every release platform into dist/chef-load_v<VERSION>_<os>_<arch>/.
# Usage: make dist VERSION=4.1.0
dist:
	@test -n "$(VERSION)" || { echo "VERSION is required, e.g. make dist VERSION=4.1.0"; exit 1; }
	rm -rf dist
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; ext=""; \
	  if [ "$$os" = windows ]; then ext=".exe"; fi; \
	  out="dist/chef-load_v$(VERSION)_$${os}_$${arch}/chef-load$$ext"; \
	  echo "building $$out"; \
	  GO111MODULE=on CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build $(LDFLAGS) -o "$$out" ./ || exit 1; \
	done

.PHONY: bin dist
