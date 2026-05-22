# AVM — Agent VM

## Project Overview

AVM (`avm`) is a **local config manager for AI coding agents** written in Go 1.23. It lets you define a reusable **Agent** — instructions, skills, MCP servers, runtime preferences — once, and then apply it to any supported target runtime (Codex, Claude Code, OpenCode, etc.). AVM owns the managed config, reports what each runtime can natively express, and keeps hand-edited files out of its way.

### Core Concepts

| Object | Description |
| --- | --- |
| **Agent** | Reusable working profile; the only object users create or edit directly |
| **Capability** | A skill or MCP server an Agent references; AVM discovers and imports them from runtimes |
| **Package** | A `.avm.zip` bundle for exporting/sharing an Agent and its capabilities |
| **Runtime** | The target tool that actually runs the Agent |

### Two Binaries

- **`avm`** — Go CLI, non-interactive plumbing. Every command takes flags or stdin, emits human text or `--json`. Designed for scripts and CI.
- **`avm-ui`** — TypeScript full-screen TUI (in `ui/`) that shells out to `avm` over the JSON contract for interactive editing and browsing.

## Architecture

The codebase follows a four-layer split (documented in `docs/rewrite-architecture-proposal.md`):

```
cmd/avm/main.go                    ← composition root (tiny)
├── internal/app/                  ← AVM-stable product model + services
│   ├── model/                     ← product model types (agent, capability, run, package, etc.)
│   └── service/                   ← use-case orchestration (AgentService, RunService, etc.)
├── internal/runtime/              ← RuntimeDriver per runtime
│   ├── driver.go / registry.go    ← Driver interface, Registry
│   ├── codex/                     ← Codex driver
│   ├── claudecode/                ← Claude Code driver
│   └── opencode/                  ← OpenCode driver
├── internal/infra/                ← filesystem + process side effects
│   ├── home/ agentstore/ capstore/ packageio/ runlog/ managedfile/ process/ fsutil/
└── internal/presentation/         ← CLI commands + rendering
    ├── cli/                       ← cobra commands, huh-powered flows
    └── render/                    ← rendering helpers
```

**Key design principle:** the `runtime.Driver` interface is the boundary. The application layer only depends on `Driver` and `Registry`; how a driver internally splits facts/adapter/boundary/launcher is its own detail.

## Building and Running

### Prerequisites

- Go 1.23+
- Node.js 22+ (for `avm-ui`)
- `corepack pnpm` (for UI build)

### Commands

```bash
make build         # bin/avm
make build-ui      # ui/dist/avm-ui.js (interactive TUI)
make build-all     # build + build-ui
make test          # go test ./...
make fmt           # gofmt -w ./cmd ./internal
make vet           # go vet ./...
make clean         # remove bin/, dist/, ui/dist/, coverage.out
```

CI runs `go build ./...`, `go vet ./...`, `test -z "$(gofmt -l .)"`, and `go test ./...`.

### Local Usage

```bash
go run ./cmd/avm --help
```

## Testing Guidelines

- Tests use the standard Go `testing` package as `*_test.go` alongside implementation.
- Prefer **table-driven tests** for validation, parsing, rendering, and CLI behavior.
- Construct fixtures **inline** with `t.TempDir()` and `t.Setenv` — tests are self-contained, no shared `fixtures/` or `testdata/` directory.
- Add tests for behavior changes, especially runtime driver mapping, capability discovery/import, agent CRUD, package install/export, and the JSON error envelope.

## Coding Style

- Target **Go 1.23**. Keep code `gofmt`-formatted.
- Small packages with clear ownership.
- Idiomatic Go names: exported = `PascalCase`, unexported = `camelCase`.
- CLI behavior in `cmd/avm/`; reusable logic in `internal/`.
- Avoid serializing secrets or machine-local paths.

### Engineering Approach

Prefer the correct long-term abstraction over the smallest local patch. When a change touches product semantics, config/state models, adapter contracts, activation, isolation boundaries, package IO, or runtime behavior, design the durable architecture first and implement toward it.

## Development Conventions

- **Communication:** When the user is exploring an idea, use Socratic clarifying questions before forcing a conclusion.
- **Commit messages:** Short imperative subjects, often with prefixes (`fix:`, `feat:`, `revert:`). Keep commits focused on one behavior or docs change.
- **PRs:** Include summary, testing results, docs updates, and separate implemented from planned behavior.
- **Security:** Treat `~/.avm` as the source of truth. `avm init` must not modify runtime config files; runtime writes go through driver-owned managed paths.

## CLI Protocol

The `avm` CLI is **plumbing only** — it never prompts. All input from flags or stdin; all output to stdout (success) or stderr (errors, human mode).

- `--json` switches between human-readable and JSON output.
- Exit code `0` = success; non-zero = failure.
- `avm run` propagates the runtime's own exit code.
- Error codes are stable and documented in `docs/api/cli-protocol.md`.

Full JSON schema derives from Go struct tags in `internal/app/model/`.

## Documentation

- `docs/api/cli-protocol.md` — stable CLI contract (error codes, JSON shapes, exit codes)
- `docs/engineering/` — detailed engineering documentation
- `docs/product/` — product specification
- `docs/rewrite-architecture-proposal.md` — current architecture proposal
- `docs/legacy-architecture.md` — historical, not maintained

## Key Files

| File | Purpose |
| --- | --- |
| `cmd/avm/main.go` | Composition root — wires drivers into `service.Container` |
| `internal/runtime/driver.go` | `Driver` interface — the boundary the application layer depends on |
| `internal/app/model/*.go` | Product model types (source of truth for JSON shapes) |
| `internal/presentation/cli/` | Cobra commands and CLI presentation |
| `docs/api/cli-protocol.md` | Stable contract between CLI and external consumers |
