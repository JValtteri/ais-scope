GO ?= go
BIN := bin/ais-scope

.PHONY: all fmt test test-frontend bench vet build build-pi smoke clean

all: fmt test vet build

fmt:
	$(GO) fmt ./...

test:
	$(GO) test ./...

test-frontend:
	bash scripts/test-frontend-alignment.sh

# Replay/query budgets are documented in docs/TESTING.md.
bench:
	$(GO) test ./internal/traffic -run '^$$' -bench 'BenchmarkPlayback' -benchtime 5x -benchmem
	$(GO) test ./internal/store -run '^$$' -bench 'BenchmarkLatestHistorical' -benchmem

vet:
	$(GO) vet ./...

build:
	mkdir -p bin
	$(GO) build -o $(BIN) ./cmd/ais-scope

# Static 32-bit ARM binary for Raspberry Pi 3B+ (32-bit Raspbian).
build-pi:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags="-s -w" -o bin/ais-scope-linux-armv7 ./cmd/ais-scope

smoke:
	bash scripts/smoke.sh

clean:
	rm -rf bin data
