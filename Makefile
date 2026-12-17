BIN := bin/
GOARCH := amd64
GOOS := linux
# When VERSION is set (e.g. by the Habitat plan) it is stamped into the binary.
# The module path includes /v4; with any other path -X silently does nothing.
VERSION ?=
LDFLAGS := $(if $(VERSION),-ldflags "-X github.com/chef/chef-load/v4/lib.VERSION=$(VERSION)")

bin:
	GO111MODULE=on CGO_ENABLED=0 GOARCH=$(GOARCH) GOOS=$(GOOS) go build $(LDFLAGS) -o $(BIN) ./

.PHONY: bin
