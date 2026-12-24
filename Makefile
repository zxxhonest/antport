APP_NAME := antport
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE     ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "unknown")
LDFLAGS  := -s -w \
	-X antport/pkg/version.Version=$(VERSION) \
	-X antport/pkg/version.Commit=$(COMMIT) \
	-X antport/pkg/version.BuildDate=$(DATE)

BIN_DIR  := bin

.PHONY: all build build-hub build-hub-embedded build-agent build-agent-ap build-agent-novhci build-agent-lite build-web proto test vet fmt clean

all: build

build: build-hub build-agent

# Hub without embedded WebUI (smallest server binary; serve web/dist separately)
build-hub:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/antportd ./cmd/antportd

# Hub with embedded Vue 3 WebUI (single-binary deployment)
build-hub-embedded: build-web
	CGO_ENABLED=0 go build -trimpath -tags embedweb -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/antportd ./cmd/antportd

# Full agent (HID + Audio + BT Roaming + Linux VHCI Proxy)
build-agent:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/ant-agent ./cmd/ant-agent

# Headless Linux BT AP agent (strips audio stack)
build-agent-ap:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags no_audio -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/linux-amd64/ant-agent-ap ./cmd/ant-agent

# Linux agent without VHCI proxy (for native-MAC controllers or pure consumers)
build-agent-novhci:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags no_vhci -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/linux-amd64/ant-agent-novhci ./cmd/ant-agent

# Minimal HID-only consumer terminal agent (strips audio + BT roaming + VHCI proxy)
build-agent-lite:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags "no_audio,no_bt_roam" -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/linux-amd64/ant-agent-lite ./cmd/ant-agent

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
