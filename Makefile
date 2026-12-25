# dtc — build, test, vet. Run `make test` before any deploy.
# The Go toolchain lives at ~/sdk/go1.27.1/bin/go on node1; override with GO=…
GO ?= go

.PHONY: test race vet build check clean

# Full suite. Tests use a fake `tmux` on PATH and a real in-process hub, so they
# never touch the host's live sessions or the live hub.
test:
	$(GO) test ./...

# Same plus the race detector — the hub Store is shared across goroutines.
race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

# Static Linux binary, as deployed (no cgo).
build:
	CGO_ENABLED=0 $(GO) build -o dtc ./cmd/dtc

# What CI / a deploy must pass.
check: vet race
	@echo "dtc: vet + race suite passed"

clean:
	rm -f dtc deploy/dtc
