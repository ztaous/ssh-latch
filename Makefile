VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
BINDIR ?= $(HOME)/.local/bin
export BINDIR
compile = CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-X main.version=$(VERSION)"

.PHONY: build check fuzz install uninstall
build:
	@test ! -L build && test ! -e build/.ssh-latch-receipt
	@mkdir -p build
	@test ! -L build/ssh-latch && test ! -d build/ssh-latch
	@test ! -d build/agent-ssh
	@test "$$(readlink build/agent-ssh)" = ssh-latch || ln -s ssh-latch build/agent-ssh
	$(compile) -o build/ssh-latch ./cmd/ssh-latch

check:
	@test -z "$$(gofmt -l cmd internal integration)" || { gofmt -l cmd internal integration; exit 1; }
	go mod verify
	go mod tidy -diff
	go vet ./...
	go test -count=1 ./...
	go test -race -count=1 ./...
	go -C integration mod verify
	go -C integration mod tidy -diff
	go -C integration vet ./...
	go -C integration test -timeout=90s -count=1 ./...
	go -C integration test -race -timeout=90s -count=1 ./...
	$(MAKE) fuzz

fuzz:
	go test -run='^$$' -fuzz=FuzzDuration -fuzztime=2s ./internal/latch
	go test -run='^$$' -fuzz=FuzzReceive -fuzztime=2s ./internal/local
	go test -run='^$$' -fuzz=FuzzPacket -fuzztime=2s ./internal/openssh

install:
	@set -eu; \
	stage=$$(mktemp -d "$${TMPDIR:-/tmp}/ssh-latch.XXXXXXXX"); \
	trap 'rm -f "$$stage/ssh-latch"; rmdir "$$stage"' EXIT; \
	$(compile) -o "$$stage/ssh-latch" ./cmd/ssh-latch; \
	go run ./internal/install install "$$stage/ssh-latch"

uninstall:
	@echo 'Remove private helper grants from all clients before uninstalling.'
	go run ./internal/install uninstall
