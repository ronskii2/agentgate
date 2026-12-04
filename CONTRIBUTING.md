# Contributing to AgentGate

Thank you for your interest in contributing to AgentGate.

## Prerequisites

- Go 1.26.10 or newer (`go.mod` pins `go 1.26.10`)
- Linux/macOS with `make` (Linux `unshare` is used by `make conformance-offline`)

## Source of Truth and Axioms

Before changing protocol or storage behavior, review:

- `docs/SPEC.md` — v1.0 specification and engineering axioms (§2)
- `docs/PHASES.md` — phase checklist, evidence, and explicit deviations
- `testdata/specs/SPEC_LOCK_NOTES.md` — upstream protocol clarifications

All code, comments, documentation, commit messages, log lines, and CLI output must be
written in English.

## Running Tests

```sh
make specs-verify          # verify frozen upstream spec digests offline
make test                  # go vet + unit and e2e tests (offline)
make conformance-offline   # full test suite inside a loopback-only network namespace
make build                 # build CGO_ENABLED=0 static binary to bin/agentgate
```

Tests that require live credentials or network access belong to `make conformance-live`
(gated behind `//go:build conformance_live`).

## Pull Requests

1. Include regression tests for every bug fix or security fix.
2. Ensure `make test` and `make conformance-offline` pass cleanly.
3. Update `docs/PHASES.md` if your change adds or modifies a deviation from `docs/SPEC.md`.
4. Keep commits focused and well-described.
