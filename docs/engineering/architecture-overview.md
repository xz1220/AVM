# AVM Architecture

This is the canonical architecture document for the Go implementation of AVM.
It describes the code that exists today, not a proposal for a future rewrite.

AVM is an Agent-first local config manager for AI coding runtimes. Users create
and edit Agents. AVM projects each Agent into a selected runtime, writes only
AVM-managed runtime config inside an isolated boundary, launches the runtime,
and reports what was written or could not be represented natively.

Product requirements live in [`docs/product/prd.md`](../product/prd.md). The
CLI and JSON wire contract live in [`docs/api/cli-protocol.md`](../api/cli-protocol.md).
Runtime-specific research lives under [`docs/engineering/runtime-research/`](runtime-research/).

## Current Scope

The durable product objects are:

| Object | Current meaning |
| --- | --- |
| Agent | The only user-owned working profile. It contains identity, instructions, capability references, and runtime preferences. |
| Capability | A reusable skill or MCP server stored in AVM's capability store and referenced by Agents. |
| Package | A `.avm.zip` bundle containing Agent YAML files and capability blobs for install/export. |
| Runtime | A registered execution backend. Current drivers are `codex`, `claude-code`, and `opencode`. |

There is no current Environment object, Memory object, active shell profile, or
manual sync state in the core model. Those ideas existed in older design docs
but were not adopted as the target architecture.

## Layer To Package Map

AVM keeps product orchestration separate from runtime translation and side
effects. `cmd/avm/main.go` is the only composition root.

| Layer | Package(s) | Responsibility |
| --- | --- | --- |
| Presentation | `internal/presentation/cli`, `internal/presentation/render` | Cobra commands, flag/stdin parsing, human and JSON rendering. The Go CLI is non-interactive plumbing; interactive UX belongs outside this layer. |
| Application model | `internal/app/model` | AVM-stable product types: `Agent`, capability records/candidates, package manifests, run previews/results, diagnostics, request DTOs, and JSON/YAML tags. |
| Application service | `internal/app/service` | Use-case orchestration: `AgentService`, `RunService`, `PackageService`, `CapabilityService`, `DiagnosticsService`, and `SystemService`. |
| Runtime integration | `internal/runtime`, `internal/runtime/{codex,claudecode,opencode}` | `Driver`, `Registry`, runtime value objects, capability discovery/export, Agent-to-runtime planning, boundary calculation, and launch specs. |
| Infrastructure | `internal/infra/{home,agentstore,capstore,packageio,runlog,process,managedfile,profileskills,fsutil}` | Filesystem and process side effects: AVM home layout, Agent YAML persistence, content-addressed capability store, package zip IO, run log, atomic runtime-managed writes, process spawning, profile shared skill sync, and low-level file helpers. |

```
cmd/avm/main.go
  -> internal/presentation/cli
       -> internal/app/service
            -> internal/app/model
            -> internal/runtime
            -> internal/infra/*
```

Runtime drivers do not import infrastructure packages. Infrastructure packages
may accept shared runtime/model value objects where that is the concrete IO
contract, for example `managedfile.Writer` applying `[]runtime.ManagedFile`.
Neither runtime nor infrastructure imports presentation or application service
packages.

## Composition Root

`cmd/avm/main.go` owns all concrete wiring:

1. Resolve the AVM home layout through `home.DefaultLayout`.
2. Construct stores and side-effect implementations: `agentstore`, `capstore`,
   `packageio`, `runlog`, `managedfile`, and `process`.
3. Build a runtime registry and register `codex.New(caps)`,
   `claudecode.New(caps)`, and `opencode.New()`.
4. Assemble `service.Container`.
5. Hand a single `cli.Deps` value to `cli.NewRoot`.

No lower package should know how the full system is assembled. Adding a service,
driver, or concrete infra implementation means adding the type in its owning
package and wiring it in `cmd/avm/main.go`.

## Application Model

`internal/app/model` is the stable AVM product model. It contains structures
AVM promises to understand, validate, render, package, and migrate. Runtime
native config DTOs, CLI-only parsing structs, and driver intermediate state do
not belong here.

Important model facts:

- `Agent` has `Identity`, `Instructions`, `Skills`, `MCP`, and `Runtimes`.
- `Identity.Name` is the current Agent identity. It must match
  `^[a-z][a-z0-9-]{0,62}$`. There is no implemented stable `agt_...` ID.
- `CapabilityKind` currently has only `skill` and `mcp`.
- `CapabilityRef` points to an AVM `CapabilityID`; it does not encode runtime
  paths or package provenance.
- `PayloadFormatSkillMD` stores a single `SKILL.md`; `PayloadFormatMCPConfigV1`
  stores canonical AVM MCP JSON.
- `PackageManifest` contains package metadata plus Agent and capability blob
  references. It does not contain environments or arbitrary include files.
- `MappingStatus` is one of `native`, `rendered_as_instructions`, `ignored`, or
  `unsupported`; runtimes use it to report how each Agent field is represented.
- `RunRequest.DriftPolicy` accepts `merge`, `discard`, or `keep`; unset drift
  policy rejects detected drift instead of silently overwriting.

JSON tags in model structs are part of the public CLI protocol. YAML tags drive
on-disk Agent files.

## Application Services

`internal/app/service` owns product rules and use-case sequencing. Services
depend on interfaces or concrete contracts from runtime and infrastructure, but
presentation depends only on `service.Container` and `model`.

| Service | Role |
| --- | --- |
| `AgentService` | Create, list, show, edit, delete, clone, and rename Agents. |
| `RunService` | Resolve runtime, sync profile skills, render a runtime plan, check drift, apply managed files, launch the runtime, and record run logs. |
| `PackageService` | Install, uninstall, export, and inspect `.avm.zip` packages. `List`/`Show` are limited until the installed-package registry exists. |
| `CapabilityService` | Discover AVM-managed and runtime-global capabilities, import runtime globals into capstore, bootstrap a runtime's globals, and read stored capability records. |
| `DiagnosticsService` | Report runtime and recent-run diagnostics. |
| `SystemService` | Initialize and report the AVM home layout. |

Services are where cross-cutting policy belongs. A runtime driver should not
decide package conflict semantics, and an infra writer should not decide whether
drift is acceptable for a user request.

## Runtime Driver Contract

`internal/runtime.Driver` is the aggregate boundary for a runtime. The
application layer sees only `Driver` and `Registry`; each driver decides how to
split internal facts, adapter, boundary, and launcher code.

Every driver implements:

| Method | Purpose |
| --- | --- |
| `Name` | Return the canonical runtime name. |
| `Facts` | Probe availability, binary path, version, capabilities, and known risks. |
| `DiscoverGlobal` | List runtime-global capabilities that are not AVM-managed. |
| `ExportGlobal` | Convert one runtime-global capability to canonical AVM content for capstore import. |
| `Plan` | Render an Agent into runtime-managed files plus field mappings and warnings. |
| `Boundary` | Return the per-Agent/runtime isolation state dir, env vars, and runtime-native skill roots. |
| `LaunchSpec` | Describe the process invocation used to launch the runtime. |

Runtime plans return `[]runtime.ManagedFile`. The application layer decides
whether to apply the plan, and `infra/managedfile` performs the actual atomic
writes. Runtime drivers should report a mapping for every Agent field they
interpret, render, ignore, or cannot support.

Current registered drivers:

- `codex`: isolated `CODEX_HOME` and `HOME`, managed `AGENTS.md`/config, skill
  and auth projection through the Codex boundary.
- `claude-code`: isolated `HOME`, `CLAUDE_CONFIG_DIR`, plugin/cache/temp/debug
  paths, managed `CLAUDE.md` and settings/auth projection.
- `opencode`: OpenClaw-style state/config/agent environment variables and
  `agent --local` launch behavior.

Runtime-specific details should stay in the driver package and, when useful for
research, in `docs/engineering/runtime-research/`.

## AVM Home Layout

`internal/infra/home` owns the AVM home directory. `$AVM_HOME` overrides the
default `~/.avm`.

```
$AVM_HOME/
  agents/        Agent YAML files
  capabilities/  Content-addressed capability records and payloads
  packages/      Installed package metadata cache
  runlog/        JSONL run records
  boundaries/    Runtime isolation state
```

The target runtime boundary layout is Agent-first:

```
$AVM_HOME/boundaries/<agent-name>/<runtime-name>/
```

Profile-level shared skills live under:

```
$AVM_HOME/boundaries/<agent-name>/shared/skills/
```

`runtime.LegacyBoundaryStateDir` exists only as a one-way compatibility bridge
from the older `$AVM_HOME/boundaries/<runtime>/<agent>` layout. New writes must
target the Agent-first layout.

## Run Flow

`RunService` implements the run path:

1. Load the Agent from `agentstore`.
2. Resolve runtime: explicit request wins; one configured runtime resolves
   automatically; multiple runtimes require exactly one default or an explicit
   `--runtime`.
3. Sync profile-level shared skills with `infra/profileskills`.
4. Ask the driver for a `runtime.Plan`.
5. Ask the driver for the runtime `Boundary`.
6. Use `managedfile.DryRun` to detect drift for previews or guarded runs.
7. Apply `runtime.ManagedFile` writes through `managedfile.Apply`.
8. Ask the driver for a `LaunchSpec`.
9. Spawn the process through `infra/process`.
10. Write the result to `infra/runlog`.

The Go CLI exposes this as non-interactive plumbing. If drift is present and no
drift policy was supplied, the service returns a typed error instead of
prompting. Interactive selection and confirmation should be built above the CLI
contract.

## Capability Flow

Capability identity is content-addressed. `capstore.Add` derives IDs from:

```
sha256(kind + "\n" + name + "\n" + content_sha256)
```

The resulting ID is prefixed as `cap_...`. Package name, runtime path, and
import source are audit metadata; they do not define identity.

Capability discovery has two surfaces:

1. AVM-managed records already in `capstore`.
2. Runtime-global discoveries returned live by `Driver.DiscoverGlobal`.

Runtime-global capabilities are never attached to Agents directly. Users must
explicitly import them, or bootstrap a runtime, so AVM can store canonical
content and Agents can reference stable IDs.

## Package Flow

Packages are `.avm.zip` files read and written by `infra/packageio`.

Install flow:

1. Read the package manifest and files.
2. Import capability blobs into capstore.
3. Rewrite Agent capability references to local content-addressed IDs.
4. Write Agent YAML files through `agentstore`, applying the requested conflict
   policy.

Export flow:

1. Read the Agent.
2. Include requested skill and MCP capability payloads from capstore.
3. Write a manifest plus Agent/capability files into a package zip.

`PackageService.List` and `PackageService.Show` do not yet have a full
installed-package registry behind them. Do not document package registry
behavior as complete until that store exists.

## Key Invariants

- `~/.avm` or `$AVM_HOME` is the AVM source of truth.
- `avm init` creates AVM-owned directories only; it must not modify runtime
  global configuration.
- The application layer never writes runtime-managed config paths directly.
  Runtime drivers plan files, and `infra/managedfile` writes them.
- Runtime writes go under the per-Agent/runtime boundary, not global runtime
  config paths.
- Agents reference capabilities by AVM capability ID, not runtime path, package
  name, or import source.
- Runtime-global discoveries must be imported before an Agent can reference
  them.
- Runtime drivers must report field mappings so users can see native support,
  rendered fallbacks, ignored fields, and unsupported fields.
- `agent edit` list flags replace the corresponding list. They are not append
  operations.
- Compatibility bridges may preserve existing user data, but they are not the
  target design.

## Not Adopted From Older Designs

Older architecture documents described concepts that are intentionally absent
from the current implementation:

- Stable `AgentProfile.id` values such as `agt_...`: the current identity is
  `Agent.Identity.Name`.
- `Environment`, `~/.avm/envs`, `avm env`, `avm use`, `avm activate`,
  `avm deactivate`, manual `avm sync`, and active shell state.
- `Memory` as a first-class AVM object.
- Cline and Cursor runtime adapters.
- Capability kinds such as commands, hooks, and toolsets.
- A package manifest that carries environments or arbitrary include files.

These concepts should not be reintroduced by copying old docs. If the product
needs one of them, update the model, services, runtime contract, CLI protocol,
and this document together.

## Where To Start Reading

- System wiring: `cmd/avm/main.go`, then `internal/app/service/container.go`.
- Product model: `internal/app/model/agent.go`,
  `internal/app/model/capability.go`, `internal/app/model/package.go`, and
  `internal/app/model/run.go`.
- Run orchestration: `internal/app/service/run.go`,
  `internal/runtime/driver.go`, `internal/runtime/types.go`, and
  `internal/infra/managedfile/writer.go`.
- Capability import: `internal/app/service/capability.go` and
  `internal/infra/capstore/store.go`.
- Runtime-specific behavior: `internal/runtime/<name>/driver.go` plus the
  matching runtime research document.
