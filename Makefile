APP_NAME := skybridge
DAEMON_NAME := skybridged
DIST_DIR := dist
VERSION ?= 0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all test test-race build build-darwin-arm64 build-darwin-amd64 build-darwin build-app clean

all: test build-darwin

test:
	go test ./...

test-race:
	go test -race -count=1 ./...

build:
	@mkdir -p $(DIST_DIR)
	go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(DAEMON_NAME) ./cmd/skybridged
	go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(APP_NAME) ./cmd/skybridge

build-darwin-arm64:
	@mkdir -p $(DIST_DIR)/darwin-arm64
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/darwin-arm64/$(DAEMON_NAME) ./cmd/skybridged
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/darwin-arm64/$(APP_NAME) ./cmd/skybridge

build-darwin-amd64:
	@mkdir -p $(DIST_DIR)/darwin-amd64
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/darwin-amd64/$(DAEMON_NAME) ./cmd/skybridged
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/darwin-amd64/$(APP_NAME) ./cmd/skybridge

build-darwin: build-darwin-arm64 build-darwin-amd64

build-app:
	./scripts/build-app.sh

clean:
	rm -rf $(DIST_DIR)
