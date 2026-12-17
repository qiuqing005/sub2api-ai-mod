.PHONY: build build-rust rust-core generate test test-unit test-integration test-e2e

VERSION ?= $(shell ./scripts/resolve-version.sh)
LDFLAGS ?= -s -w -X main.Version=$(VERSION)

build:
	CGO_ENABLED=0 go build -tags embed -ldflags="$(LDFLAGS)" -trimpath -o bin/server ./cmd/server

RUSTC ?= rustc
rust-core:
	@test "$$(go env GOOS)/$$(go env GOARCH)" = linux/amd64
	mkdir -p bin
	$(RUSTC) --edition=2021 --crate-type staticlib -C opt-level=3 -C relocation-model=pic rust/json_core.rs -o bin/libsub2json.a

build-rust: rust-core
	CGO_ENABLED=1 go build -tags 'embed,rustcore,netgo,osusergo' -ldflags="$(LDFLAGS) -linkmode=external -extldflags=-static" -trimpath -o bin/server-rust ./cmd/server

generate:
	go generate ./ent
	go generate ./cmd/server

test:
	go test ./...
	golangci-lint run ./...

test-unit:
	go test -tags=unit ./...

test-integration:
	go test -tags=integration ./...

test-e2e:
	./scripts/e2e-test.sh

test-e2e-local:
	go test -tags=e2e -v -timeout=300s ./internal/integration/...
