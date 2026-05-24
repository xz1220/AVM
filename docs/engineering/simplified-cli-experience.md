# Simplified CLI Experience

## Status

Proposal.

This document turns the multi-agent design discussion into an implementation
plan for making AVM feel closer to `gvm`: short daily commands, one primary
object in the user's head, and advanced internals available only when needed.

## Problem

The current daily command exposes too much of AVM's internal model:

```sh
avm run mbti --runtime claude-code --drift discard
```

That command asks the user to understand at least four concepts before the
first successful run:

- Agent/profile name: `mbti`.
- Runtime adapter: `claude-code`.
- Drift policy: `discard`.
- Run boundary and managed files, which appear in preview output and warnings.

By contrast, tools like `gvm` feel simple because the daily model has one main
object and a few short verbs:

```sh
gvm install 1.22.0
gvm list
gvm use 1.22.0
```

AVM should keep the full explicit command surface for scripts and debugging,
but the first-run and daily-run path should not require repeated `--runtime`
and `--drift` flags.

## Product Goal

The target mental model is:

> AVM manages the current agent profile, and `avm run` launches it.

Daily users should only need to understand:

- **Profile**: the configured agent identity, instructions, skills, and runtime
  preferences. This is the primary user-facing object.
- **Runtime**: the execution engine behind a profile. It should be selected
  once, inferred when safe, or overridden explicitly.
- **Skills**: profile-level capabilities. This is the user-facing name for the
  capability surface in daily commands.
- **Defaults**: sticky choices for profile, runtime, and drift behavior.

The long-term daily flow should be:

```sh
avm setup
avm list
avm use mbti --runtime claude-code --drift discard
avm run
```

After `use`, the short form should be enough:

```sh
avm run
```

For one-off runs, this should also work:

```sh
avm run mbti
```

The existing explicit form remains valid:

```sh
avm run mbti --runtime claude-code --drift discard
```

## Command Tiers

### Daily Commands

These commands should be shown first in `avm --help` and README quick starts.

| Command | Meaning |
| --- | --- |
| `avm setup` | First-run setup and capability import. |
| `avm list` | List profiles, with current/default markers and resolved runtime. |
| `avm use <profile>` | Set the active profile and optional defaults. |
| `avm run [profile]` | Launch the selected or named profile. |
| `avm skills [profile]` | Show profile skills; later add/remove/search skills. |
| `avm defaults` | Show or edit sticky defaults. |
| `avm doctor` | Diagnose runtime, auth, preferences, and boundary state. |

### Advanced Commands

These commands remain stable and scriptable, but are presented as reference or
debugging commands instead of the normal path.

| Command | Role |
| --- | --- |
| `avm agent ...` | Full profile CRUD and low-level profile inspection. |
| `avm runtime ...` | Runtime registry and availability inspection. |
| `avm capability ...` | Low-level capability store operations. |
| `avm package ...` | Package install/export/inspect lifecycle. |
| `avm shell ...` | Shell integration management. |
| `avm status [agent]` | Detailed status report. |
| `avm completion ...` | Shell completions. |
| `avm uninstall ...` | Removal workflow. |

## CLI Semantics

### `avm list`

`avm list` is a daily alias for profile listing.

It should render:

- all installed profiles,
- the active profile marker,
- the effective runtime when it can be resolved,
- drift/default summary when configured,
- skill count when cheap to compute.

Example:

```text
* mbti          claude-code   14 skills   drift=discard
  reviewer      codex          8 skills    drift=ask
  docs-writer   --             5 skills    runtime needed
```

Machine output should use a dedicated model type, for example
`[]ProfileListItem`, rather than overloading `AgentSummary` if the resolved
runtime/default source needs to be included.

### `avm use <profile>`

`avm use` writes user intent into AVM-owned preferences.

Examples:

```sh
avm use mbti
avm use mbti --runtime claude-code
avm use mbti --runtime claude-code --drift discard
```

The first implementation should use AVM home as the source of truth:

```text
$AVM_HOME/preferences.yaml
```

Project-specific preferences may be supported without writing into the project
by keying entries by canonical working directory inside AVM home. This preserves
the repository rule that `~/.avm` is the source of truth.

Suggested flags:

| Flag | Meaning |
| --- | --- |
| `--runtime <runtime>` | Persist the runtime for this profile. |
| `--drift <policy>` | Persist the drift policy for this profile. |
| `--scope user` | Default scope; applies across directories. |
| `--scope project` | Applies to the current project path, stored under AVM home. |

The command should not launch a runtime. It only updates preferences and prints
the effective next run:

```text
Active profile: mbti
Runtime:        claude-code  (profile default)
Drift:          discard      (profile default)

Next: avm run
```

### `avm run [profile]`

`avm run` should accept an optional profile argument:

- With a profile argument, run that profile.
- Without a profile argument, resolve the active profile from preferences.
- Explicit flags still win over all defaults.

The run request should be resolved before calling the existing run path:

```text
RunIntent
  -> ProfileResolver
  -> RuntimeResolver
  -> DriftResolver
  -> ResolvedRunRequest
  -> RunService
```

`ResolvedRunRequest` should contain the final profile, runtime, drift policy,
and resolution sources so renderers and JSON callers can explain what happened.

Example human output before launch:

```text
Agent:    mbti
Runtime:  claude-code (from preferences)
Drift:    discard (from preferences)
Boundary: /Users/.../.avm/boundaries/mbti/claude-code
```

### `avm skills [profile]`

`skills` is the daily facade over capabilities.

Phase 1:

```sh
avm skills
avm skills mbti
```

It should show profile-shared and explicitly referenced skills using user-facing
names, not capability IDs.

Phase 2:

```sh
avm skills add <skill>
avm skills remove <skill>
avm skills search <query>
avm skills update
```

The low-level `capability` namespace remains the authoritative import/show/list
surface for scripts.

### `avm defaults`

`defaults` is the explicit editor for sticky choices.

Examples:

```sh
avm defaults
avm defaults set profile mbti
avm defaults set runtime claude-code --profile mbti
avm defaults set drift discard --profile mbti
avm defaults unset runtime --profile mbti
avm defaults explain
```

`explain` should show the resolution chain and source for every value:

```text
profile: mbti          from user preferences
runtime: claude-code   from profile preferences
drift:   discard       from profile preferences
```

## Resolution Rules

Each axis resolves independently. The target precedence is:

1. CLI flag or positional argument.
2. Project-scoped AVM preference.
3. Profile-scoped AVM preference.
4. User-scoped AVM preference.
5. Agent YAML runtime default, when exactly one runtime preference is marked
   `default: true`.
6. Single configured runtime on the profile.
7. Single installed compatible runtime, when compatibility can be established.
8. Structured error with a concrete suggested command.

The Go CLI currently has a stable protocol requirement: it does not prompt.
Therefore this proposal should not add interactive prompts to the Go CLI. UI
frontends can still use structured errors to prompt and reissue commands.

### Runtime Ambiguity

If runtime resolution fails because multiple choices remain, the error should
remain structured and actionable.

Human example:

```text
avm: agent "mbti" can run on codex or claude-code; choose once with:
     avm use mbti --runtime claude-code
```

JSON example:

```json
{
  "error": {
    "code": "RUNTIME_AMBIGUOUS",
    "message": "agent \"mbti\" has multiple runtimes",
    "details": {
      "agent": "mbti",
      "runtimes": ["codex", "claude-code"],
      "suggested_command": "avm use mbti --runtime claude-code"
    }
  }
}
```

### Drift Policy

Drift should become a sticky run policy instead of a repeated daily flag.

Existing policies remain:

| Policy | Meaning |
| --- | --- |
| `keep` | Keep existing boundary edits for this run. |
| `merge` | Merge AVM-managed desired config with drift where supported. |
| `discard` | Replace drift with the AVM-managed desired state. |
| empty | Ask/unknown. In the non-interactive CLI this means return `DRIFT_DETECTED`. |

The safe default is still no implicit destructive action. Users opt into a
sticky policy:

```sh
avm use mbti --drift discard
```

Then future runs no longer need:

```sh
--drift discard
```

When drift is detected and no policy can be resolved, keep the existing
`DRIFT_DETECTED` behavior but add a suggested command:

```text
avm: managed runtime files changed; choose a policy once with:
     avm defaults set drift discard --profile mbti
```

## Preference Data Model

The first implementation should keep preferences in AVM home.

Suggested file:

```text
$AVM_HOME/preferences.yaml
```

Suggested schema:

```yaml
version: 1
active_profile: mbti

defaults:
  runtime: claude-code
  drift: ask

profiles:
  mbti:
    runtime: claude-code
    drift: discard

projects:
  /Users/danielxing/repos/code/agent-vm:
    active_profile: mbti
    profiles:
      mbti:
        runtime: claude-code
```

Rules:

- User and project preferences are AVM state, not portable package content.
- Agent YAML remains the portable profile definition.
- Preferences never copy secrets.
- Runtime boundary content remains under
  `$AVM_HOME/boundaries/<agent>/<runtime>/`.
- Writes should be atomic and mode `0600` because preferences can contain local
  paths.

## Architecture

### Application Model

Add model types for preference and resolution results:

```go
type PreferenceScope string
type ResolutionSource string

type Preferences struct {
    Version       int
    ActiveProfile string
    Defaults      RunDefaults
    Profiles      map[string]RunDefaults
    Projects      map[string]ProjectPreferences
}

type RunIntent struct {
    Agent       string
    Runtime     string
    DriftPolicy DriftPolicy
    CWD         string
}

type ResolvedRunRequest struct {
    Request model.RunRequest
    Sources RunResolutionSources
}
```

The exact field placement can differ, but the product model should distinguish:

- user intent,
- persisted preferences,
- resolved request,
- resolution source.

### Application Service

Add services that own product rules:

| Service | Responsibility |
| --- | --- |
| `PreferenceService` | Read/write active profile and sticky defaults. |
| `RunResolver` | Resolve profile, runtime, and drift into a `RunRequest`. |
| `ProfileFacade` | Daily list/use operations over existing AgentService. |
| `SkillFacade` | Daily skills view over capability store and profile-shared skills. |

`RunService` should continue to own execution:

```text
load agent
sync profile skills
ask runtime driver for plan and boundary
check drift
write managed files
launch process
record run
```

The new resolver should sit before `RunService` and produce the explicit
request that `RunService` already expects.

### Infrastructure

Add an AVM-owned preference store:

```text
internal/infra/prefstore
```

Responsibilities:

- load `$AVM_HOME/preferences.yaml`,
- save atomically,
- validate schema version,
- preserve unknown future fields only if the implementation can do so safely,
- canonicalize project paths before lookup,
- avoid importing runtime packages.

The store should not decide runtime or drift policy. It only reads and writes
data.

### Presentation

Add daily cobra commands:

```text
internal/presentation/cli/list.go
internal/presentation/cli/use.go
internal/presentation/cli/defaults.go
internal/presentation/cli/skills.go
```

Update `run.go` so `avm run [agent]` accepts zero or one argument. The command
builds a `RunIntent`, calls the resolver, and then calls the existing runner.

Presentation owns:

- command names and flags,
- human and JSON rendering,
- help grouping,
- error rendering.

Presentation must not own:

- runtime selection policy,
- drift selection policy,
- preference merge rules,
- runtime compatibility rules.

### Runtime Integration

Runtime drivers should not know about `use`, `defaults`, or profile activation.
They may expose additional metadata later:

```go
type RuntimeFacts struct {
    Name      string
    Available bool
    Version   string
    SupportsSkills bool
}
```

That metadata can improve auto-resolution, but the resolver remains the owner
of selection policy.

## CLI Protocol Impact

The existing `docs/api/cli-protocol.md` contract says the Go CLI never prompts.
This proposal keeps that invariant.

New commands need JSON payloads and error details:

| Command | JSON payload |
| --- | --- |
| `avm list --json` | `[]ProfileListItem` |
| `avm use --json` | `UseResult` |
| `avm defaults --json` | `PreferencesView` |
| `avm defaults explain --json` | `ResolutionExplanation` |
| `avm skills --json` | `[]ProfileSkillSummary` |

Existing errors can be extended non-breakingly by adding `suggested_command` to
`details` for:

- `RUNTIME_AMBIGUOUS`,
- `RUNTIME_MISSING`,
- `DRIFT_DETECTED`,
- `MISSING_INPUT`.

## Migration and Compatibility

Compatibility rules:

- Keep `avm agent`, `avm capability`, `avm runtime`, and `avm package`.
- Keep `avm run <agent> --runtime <runtime> --drift <policy>`.
- Add daily commands as facades, not replacements.
- Keep Agent YAML as the portable definition; do not write preferences into
  package exports.
- On first use of `avm run <agent> --runtime <runtime> --drift <policy>`, it is
  acceptable to print a one-time tip:

```text
Tip: save this choice with:
  avm use mbti --runtime claude-code --drift discard
```

Suggested rollout:

1. Add `prefstore`, model types, and `PreferenceService`.
2. Add `avm defaults` and `avm use`.
3. Teach `avm run` to resolve missing profile/runtime/drift from preferences.
4. Add `avm list` as the daily profile list.
5. Add `avm skills` as a daily facade over skills/capabilities.
6. Update help output and README quick start.
7. Update CLI protocol docs with the new JSON payloads.

## Risks

| Risk | Mitigation |
| --- | --- |
| Hidden defaults make runs feel surprising. | Always render resolution source in human mode; provide `avm defaults explain`. |
| Sticky `discard` can overwrite boundary edits. | Never default to `discard`; require explicit `use` or `defaults set`. |
| Project-specific behavior creates confusion. | Store project scope under AVM home and show the matched path in `explain`. |
| Existing scripts depend on current commands. | Preserve all current command forms and error codes. |
| CLI starts prompting and breaks automation. | Keep Go CLI non-interactive; UI prompts by interpreting structured errors. |
| Runtime auto-selection picks the wrong adapter. | Only auto-select on exact single candidate; otherwise return an actionable error. |
| Preference file races during concurrent runs. | Use atomic writes and, if needed, a lock file around preference updates. |

## Test Plan

### Unit Tests

- Preference store load/save, missing file, malformed YAML, schema version.
- Path canonicalization for project-scoped preferences.
- Resolution precedence:
  - CLI flag,
  - project preference,
  - profile preference,
  - user default,
  - Agent YAML default runtime,
  - single configured runtime,
  - ambiguity error.
- Drift resolution with no default, profile default, and CLI override.
- Suggested commands on runtime and drift errors.

### Service Tests

- `avm use` updates active profile without touching Agent YAML.
- `avm use --runtime` rejects unknown runtimes.
- `avm run` without an argument uses active profile.
- `avm run <profile>` uses persisted runtime and drift policy.
- Existing explicit `avm run <profile> --runtime ... --drift ...` remains
  unchanged.

### CLI Tests

- Human output for `avm list`, `avm use`, `avm defaults`, `avm defaults explain`.
- JSON output payloads for new commands.
- `avm run` accepts zero or one profile argument.
- Non-interactive ambiguity returns an error; it never blocks waiting for input.
- Help output lists daily commands first and advanced commands separately.

### Integration Tests

Use `t.TempDir()` and a fake runtime registry:

1. New user runs `avm use mbti --runtime claude-code --drift discard`, then
   `avm run`.
2. Multiple runtimes and no default returns `RUNTIME_AMBIGUOUS` with a suggested
   `avm use` command.
3. Drift detected with no default returns `DRIFT_DETECTED` with a suggested
   `avm defaults set drift ...` command.
4. Explicit flags override stored preferences.
5. Project-scoped preferences override user-scoped preferences only when the
   current working directory matches.

## Open Questions

1. Should `profile` become the public word everywhere, with `agent` retained as
   a compatibility namespace, or should docs use "Agent profile" for a while?
2. Should project scope be included in phase 1, or should the first cut only
   support user/profile defaults under AVM home?
3. Should `avm setup` ask for default drift in an external UI flow, or should it
   remain purely diagnostic/import-oriented?
4. Should `avm list` show packages and runtimes via `avm list runtimes` /
   `avm list packages`, or should daily list stay profile-only?
