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
| Agent | The user-owned working configuration. It contains identity, instructions, capability references, and runtime preferences. |
| Capability | A reusable skill or MCP server stored in AVM's capability store and referenced by Agents. |
| Package | A `.avm.zip` bundle containing Agent YAML files and capability blobs for install/export. |
| Runtime | A registered execution backend. Current drivers are `codex`, `claude-code`, `opencode`, and `agy`. |

There is no current Environment object, Memory object, active shell profile, or
manual sync state in the core model. Those ideas existed in older design docs
but were not adopted as the target architecture.

### Vocabulary: Agent vs profile

Agent remains the product and model noun. "Profile" is CLI-facing vocabulary
for an Agent selected as a sticky working default, for example
`avm use <profile>` and `avm run [profile]`.

The preference layer's `Profile*` Go type names, such as
`model.ProfilePreference` and `model.ProfileListItem`, describe preference
records and daily CLI projections. They do not introduce a second product
object. Existing on-disk YAML keys and JSON contract names are unchanged.

## Layer To Package Map

AVM keeps product orchestration separate from runtime translation and side
effects. `cmd/avm/main.go` is the only composition root.

| Layer | Package(s) | Responsibility |
| --- | --- | --- |
| Public SDK | `pkg/avm` | Reusable Go SDK for external hosts: declarative `AgentSpec` YAML load/parse/marshal, open-standard Agent Plugins 1.0 `LoadPluginDir`, `Materialize` for read-only global inheritance plus per-Agent isolated boundary projection, and `PrepareRun` for single-turn dynamic plugin overlays across `codex`, `claude-code`, `opencode`, and `agy`. Pure configuration/boundary layer; never imports `pkg/runner`. |
| Optional CLI Runner SDK | `pkg/runner` | Standalone, zero-dependency execution engine for local `codex`, `claude`, and `agy` CLIs: pre-launch permission validation, argument building (`--add-dir` dedup, secret/prompt redaction), Unix process-group cleanup, streaming idle + hard wall-clock timeouts, and real-time `OnStep` / `OnSessionRef` / `Usage` parsing. |
| Presentation | `internal/presentation/cli`, `internal/presentation/render` | Cobra commands, flag/stdin parsing, human and JSON rendering. The Go CLI is non-interactive plumbing; interactive UX belongs outside this layer. |
| Application model | `internal/app/model` | AVM-stable product types: `Agent`, capability records/candidates, package manifests, run previews/results, diagnostics, request DTOs, and JSON/YAML tags. |
| Application service | `internal/app/service` | Use-case orchestration: `AgentService`, `RunService`, `PreferenceService`, `PackageService`, `CapabilityService`, `DiagnosticsService`, and `SystemService`. |
| Runtime integration | `internal/runtime`, `internal/runtime/{codex,claudecode,opencode,agy}` | `Driver`, `Registry`, runtime value objects, capability discovery/export, Agent-to-runtime planning, boundary calculation, and launch specs. |
| Infrastructure | `internal/infra/{home,agentstore,capstore,packageio,prefstore,runlog,process,managedfile,boundarymigrate,profileskills,fsutil}` | Filesystem and process side effects: AVM home layout, Agent YAML persistence, content-addressed capability store, package zip IO, preferences YAML persistence with locking, run log, atomic runtime-managed writes, process spawning, legacy boundary migration, profile shared skill filesystem primitives, and low-level file helpers. |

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
   `packageio`, `prefstore`, `runlog`, `managedfile`, `boundarymigrate`, and
   `process`.
3. Build a runtime registry and register `codex.New(caps)`,
   `claudecode.New(caps)`, `opencode.New()`, and `agy.New(caps)`.
4. Assemble `service.Container`, including `PreferenceService`, and inject the
   preference manager as the run resolver.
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
- `RunIntent` captures raw CLI intent before sticky preferences are applied.
  `ResolvedRunRequest` bridges that intent to a concrete `RunRequest` plus
  `RunResolution` metadata.
- `RunRequest.DriftPolicy` accepts `merge`, `discard`, or `keep`. Unset drift
  policy returns `DRIFT_DETECTED` when drift exists. `keep` excludes drifted
  files with reason `updated` from apply so user boundary edits survive for the
  run. `discard` overwrites by applying every planned file. `merge` returns
  `DRIFT_MERGE_UNSUPPORTED` until merge-back into the Agent is implemented.

JSON tags in model structs are part of the public CLI protocol. YAML tags drive
on-disk Agent files.

## Application Services

`internal/app/service` owns product rules and use-case sequencing. Services
depend on interfaces or concrete contracts from runtime and infrastructure, but
presentation depends only on `service.Container` and `model`.

| Service | Role |
| --- | --- |
| `AgentService` | Create, list, show, edit, delete, clone, and rename Agents. |
| `RunService` | Resolves raw run intent through an injected `RunResolver`, loads Agent/runtime, invokes boundary migration and profile skill sync seams, renders a runtime plan, checks drift, applies managed files, launches the runtime, and records run logs. |
| `PreferenceService` | Owns sticky defaults for `avm use` and `avm defaults`, lists CLI profiles, and resolves `model.RunIntent` into `model.ResolvedRunRequest` through `ResolveRun`. Its store lives in `internal/infra/prefstore`. |
| `PackageService` | Install, uninstall, export, and inspect `.avm.zip` packages. `List`/`Show` are limited until the installed-package registry exists. |
| `CapabilityService` | Discover AVM-managed and runtime-global capabilities, import runtime globals into capstore, bootstrap a runtime's globals, and read stored capability records. |
| `DiagnosticsService` | Report runtime and recent-run diagnostics. |
| `SystemService` | Initialize and report the AVM home layout. |

Services are where cross-cutting policy belongs. A runtime driver should not
decide package conflict semantics, and an infra writer should not decide whether
drift is acceptable for a user request.

`ProfileSkillSyncer` in `internal/app/service/skillsync.go` owns cross-runtime
profile shared skill promotion. `internal/infra/profileskills` only provides
filesystem primitives: `SameSkillManifest` and `CopySkillDir`.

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
| `LaunchSpec` | Describe the process invocation used to launch the runtime, using caller facts from `runtime.LaunchOptions`. |

Runtime plans return `[]runtime.ManagedFile`. The application layer decides
whether to apply the plan, and `infra/managedfile` performs the actual atomic
writes. Runtime drivers should report a mapping for every Agent field they
interpret, render, ignore, or cannot support.

`LaunchSpec(ctx, agent, plan, runtime.LaunchOptions{ProjectDir: ...})` receives
the caller's project directory when the CLI knows it. `runtime.LaunchSpec.Env`
contains child environment overrides only; `internal/infra/process` merges those
over `os.Environ` before spawning. Drivers signal a missing runtime binary by
wrapping `runtime.ErrBinaryNotAvailable`; the service maps that to
`RUNTIME_BINARY_MISSING`. Other launch-spec failures remain
`RUNTIME_PLAN_FAILURE`.

Current registered drivers:

- `codex`: isolated `CODEX_HOME` and `HOME`, managed `AGENTS.md`/config, skill
  and auth projection through the Codex boundary.
- `claude-code`: isolated `HOME`, `CLAUDE_CONFIG_DIR`, plugin/cache/temp/debug
  paths, managed `CLAUDE.md` and settings/auth projection.
- `opencode`: OpenClaw-style state/config/agent environment variables and
  `agent --local` launch behavior.
- `agy`: native `.agents/plugins/<agent>/` bundle projection (`plugin.json`,
  `mcp_config.json`, `skills/<name>/SKILL.md`, and `rules/AGENTS.md`) mounted
  via `--add-dir <boundary>` without synthetic environment variables.

Runtime-specific details should stay in the driver package and, when useful for
research, in `docs/engineering/runtime-research/`.

## Public SDK (`pkg/avm`)

External Go hosts can embed AVM's declarative Agent model and boundary
materializer directly without invoking the CLI subprocess by importing
`github.com/xz1220/agent-vm/pkg/avm`.

- **Declarative config (`AgentSpec`)**: `LoadAgentFile`, `ParseAgentYAML`, and
  `MarshalAgentYAML` read and write portable `agent.yaml` specs aligned with
  `internal/app/model.Agent`. Beyond `identity`, `instructions`, `skills`,
  `mcp`, and `runtimes` (with `model`, `effort`, and `default` hints),
  `AgentSpec` supports `inherit_global`, `disabled_skills`, `disabled_mcp`, and
  inline `mcp_servers`.
- **Default-inherit + per-Agent divergence (`Materialize`)**:
  `Materialize(ctx, MaterializeOptions{...})` projects an `AgentSpec` into a
  caller-owned `BoundaryDir` and returns a `*PreparedBoundary` containing
  normalized runtime name, `Env` overrides, `LaunchArgs` (such as
  `["--add-dir", StateDir]` for `agy`), `InstructionsFile`/`InstructionsText`,
  `SessionsDir`, sorted `EffectiveSkills`/`EffectiveMCP`, `Mappings`, and
  non-fatal `Warnings`.
  - When `InheritGlobal` is `true`, `Materialize` performs a strictly read-only
    scan of the user's global runtime home (`UserHomeDir`, defaulting to
    `os.UserHomeDir()`), drops entries listed in `DisabledSkills` /
    `DisabledMCP`, and layers local `<AgentDir>/skills/`, `SkillDirs`, and
    inline `MCPServers` on top so same-named local definitions override global
    ones.
  - When `InheritGlobal` is `false`, no global skills or MCP servers are
    imported (strict blank-slate mode).
  - All boundary writes are atomic (`temp -> rename`, with `0600` mode for
    configs and credentials) and confined within `BoundaryDir`; the user's home
    directory is never modified.
- **Open-standard plugin loading & single-turn overlay (`LoadPluginDir`, `PrepareRun`)**:
  - `LoadPluginDir(dir)` parses an Agent Plugins 1.0 directory (`plugin.json` or
    `.claude-plugin/plugin.json`, `mcp.json`, `skills/`, and `rules/*.md`) into
    a runtime-neutral `PluginSpec`.
  - `PrepareRun(ctx, PrepareRunOptions{Base, Plugins, TempDir})` overlays
    `Plugins` for a single execution inside a private `0700` temporary directory
    (Codex `-c mcp_servers.*` + overlaid per-run `CODEX_HOME` skills; Claude
    Code `0600` temporary JSON + `--mcp-config` / `--plugin-dir`; AGY per-run
    `.agents/plugins/<name>/` + `--add-dir`) without mutating `Base.StateDir`,
    and returns an idempotent `Cleanup` closure that never touches
    `Base.SessionsDir`.

## Optional CLI Runner SDK (`pkg/runner`)

External hosts that want a shared, battle-tested subprocess execution layer for
`codex`, `claude`, and `agy` can import `github.com/xz1220/agent-vm/pkg/runner`
independently of `pkg/avm`.

- **Strict isolation**: `pkg/avm` remains a pure configuration and boundary
  materialization layer and never imports `pkg/runner` (enforced by static AST
  unit test). `pkg/runner` uses only the Go standard library and contains no
  host-specific domain logic.
- **Composable with `pkg/avm`**: `PreparedBoundary` and `PreparedRun` outputs
  (`Env`, `LaunchArgs`) plug directly into `runner.Request.ExtraEnv` (or
  `Request.Env`) and `Request.LaunchArgs`, with automatic AGY `--add-dir`
  deduplication and token/prompt redaction in `Result.SanitizedArgs`.
- **Execution reliability**: Unix `Setpgid` process-group isolation with
  `SIGTERM` -> grace -> `SIGKILL` teardown (plus cross-platform `!unix` build
  support), activity-refreshed `IdleTimeout` combined with a wall-clock
  `HardMaxTimeout` ceiling, real-time `OnStep` / `OnSessionRef` callbacks,
  token `Usage` aggregation, and structured JSON error extraction when `stderr`
  is empty.

## AVM Home Layout

`internal/infra/home` owns the AVM home directory. `$AVM_HOME` overrides the
default `~/.avm`.

```
$AVM_HOME/
  agents/        Agent YAML files
  capabilities/  Content-addressed capability records and payloads
  packages/      Installed package metadata cache
  preferences.yaml  Sticky defaults for active profile, runtime, and drift
  runlog/        JSONL run records
  boundaries/    Runtime isolation state
```

Preference updates use an adjacent `$AVM_HOME/preferences.yaml.lock` file.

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

`RunService` exposes both raw-intent and resolved-request entry points. The CLI
calls `PreviewIntent` or `ExecuteIntent` with `model.RunIntent`.

1. `PreviewIntent` and `ExecuteIntent` resolve the intent through the injected
   `RunResolver`, currently `PreferenceManager.ResolveRun`. The resolved
   `RunRequest` carries the Agent/profile, runtime, drift policy, and
   `ProjectPath`; the service attaches `RunResolution` metadata to the returned
   preview or result.
2. The resolved path loads the Agent from `agentstore`.
3. The service resolves the runtime driver from the registry.
4. Preview path: ask the driver for `Plan`, ask for `Boundary`, then run
   `managedfile.DryRun`. Preview is strictly read-only: it does not migrate
   boundaries, sync profile skills, apply files, build a launch spec, spawn a
   process, or write a run log.
5. Run path: ask the driver for `Boundary`; migrate the legacy
   `$AVM_HOME/boundaries/<runtime>/<agent>` layout through the `BoundaryMigrator`
   seam; sync profile shared skills through the `SkillSync` seam; ask the driver
   for `Plan`; run `managedfile.DryRun`; filter planned files through the drift
   policy; and apply the remaining files with `managedfile.Apply`.
6. Run path then calls
   `LaunchSpec(ctx, agent, plan, runtime.LaunchOptions{ProjectDir: req.ProjectPath})`,
   spawns the process through `infra/process`, and writes the result to
   `infra/runlog`.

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

Older architecture documents described concepts that are not all in the same
state anymore.

Since adopted:

- `avm use` and persisted active-profile/default state exist through the
  preference store. `internal/infra/prefstore` persists
  `$AVM_HOME/preferences.yaml`; `internal/app/service/preferences.go` resolves
  sticky defaults; `internal/presentation/cli/preferences.go` exposes
  `avm use`, `avm defaults`, and `avm list`.

Still intentionally absent:

- Stable `AgentProfile.id` values such as `agt_...`: the current identity is
  `Agent.Identity.Name`.
- `Environment`, `~/.avm/envs`, and `avm env`.
- Shell-env activation state, including `avm activate` and `avm deactivate`.
- Manual `avm sync`. Profile shared skill sync is part of the run service path,
  not a separate user command.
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
  `internal/app/model/capability.go`, `internal/app/model/package.go`,
  `internal/app/model/run.go`, and `internal/app/model/preferences.go`.
- Preference resolution: `internal/app/service/preferences.go`,
  `internal/infra/prefstore/store.go`, and
  `internal/presentation/cli/preferences.go`.
- Run orchestration: `internal/app/service/run.go`,
  `internal/app/service/skillsync.go`,
  `internal/runtime/driver.go`, `internal/runtime/types.go`, and
  `internal/infra/managedfile/writer.go`.
- Boundary migration: `internal/infra/boundarymigrate/migrate.go`.
- Capability import: `internal/app/service/capability.go` and
  `internal/infra/capstore/store.go`.
- Runtime-specific behavior: `internal/runtime/<name>/driver.go` plus the
  matching runtime research document.
