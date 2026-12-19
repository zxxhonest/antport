APP_NAME := antport
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE     ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "unknown")
LDFLAGS  := -s -w \
	-X antport/pkg/version.Version=$(VERSION) \
	-X antport/pkg/version.Commit=$(COMMIT) \
	-X antport/pkg/version.BuildDate=$(DATE)

BIN_DIR  := bin

.PHONY: all build build-hub build-agent build-web proto test vet fmt clean

all: build

build: build-hub build-agent

build-hub:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/antportd ./cmd/antportd

build-hub-embedded: build-web
	CGO_ENABLED=0 go build -tags embedweb -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/antportd ./cmd/antportd

build-agent:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/ant-agent ./cmd/ant-agent

build-web:
	cd web && npm install && npm run build

proto:
	./scripts/gen-proto.sh

test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w ./cmd ./internal ./pkg

clean:
	rm -rf $(BIN_DIR) web/dist
