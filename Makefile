# AgentGate build and verification targets. See docs/PHASES.md for the gate procedure.

GO      ?= go
GOFLAGS := -trimpath
LDFLAGS := -s -w
export CGO_ENABLED := 0

.PHONY: specs specs-verify build test conformance-offline conformance-live bench

## Phase 0: download primary protocol sources and pin them in MANIFEST.lock.json.
specs:
	./scripts/fetch_specs.sh

## Phase 0: verify frozen sources against MANIFEST.lock.json (offline).
specs-verify:
	./scripts/fetch_specs.sh --verify

build:
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o bin/agentgate ./cmd/agentgate

## Must pass without network access or external secrets (SPEC §8.2.1).
test:
	$(GO) vet ./...
	$(GO) test ./...

## Runs every test inside a network namespace with loopback only (SPEC §8.2.1).
conformance-offline: specs-verify
	./scripts/offline.sh $(GO) test -count=1 ./...

## Release gate (SPEC §8.2.2): refuses to "pass" when live credentials are missing.
conformance-live:
	@for v in STRIPE_RESTRICTED_TEST_KEY BASE_SEPOLIA_RPC_URL X402_TEST_BUYER_KEY; do \
		if [ -z "$$(printenv $$v)" ]; then echo "conformance-live: $$v is not set" >&2; exit 2; fi; \
	done
	$(GO) test -tags conformance_live -count=1 ./...

bench:
	@echo "bench: not implemented yet (Phase 4, SPEC §8.1)" >&2; exit 1
