BIN := bin/
GOARCH := amd64
GOOS := linux

bin:
	GO111MODULE=on CGO_ENABLED=0 GOARCH=$(GOARCH) GOOS=$(GOOS) go build -o $(BIN) ./

.PHONY: bin
