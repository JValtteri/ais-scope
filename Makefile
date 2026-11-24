GO ?= go
BIN := bin/ais-scope

.PHONY: all fmt test test-frontend vet build smoke clean

all: fmt test vet build

fmt:
	$(GO) fmt ./...

test:
	$(GO) test ./...

test-frontend:
	bash scripts/test-frontend-alignment.sh

vet:
	$(GO) vet ./...

build:
	mkdir -p bin
	$(GO) build -o $(BIN) ./cmd/ais-scope

smoke:
	bash scripts/smoke.sh

clean:
	rm -rf bin data
