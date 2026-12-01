// Package avm exposes AVM's portable Agent specification and isolated runtime
// boundary materializer as a reusable Go SDK for external hosts.
//
// A host describes an Agent (or Bot) declaratively via [AgentSpec] — loaded
// from YAML with [LoadAgentFile] / [ParseAgentYAML] or constructed in memory —
// and projects it into an isolated per-Agent runtime directory via
// [Materialize].
//
// Core guarantees:
//
//   - Inherit-global + per-Agent independent evolution: setting
//     AgentSpec.InheritGlobal = true performs a strictly read-only scan of the
//     user's global runtime environment (skills, MCP servers, and auth
//     credentials), then applies DisabledSkills / DisabledMCP exclusions and
//     overlays local skills and inline MCPServers so each Agent can diverge
//     independently without polluting global state or sibling Agents.
//   - Read-only user home: Materialize never writes to, modifies, or deletes
//     files inside the user's home directory (~/.codex, ~/.agents, ~/.claude,
//     ~/.openclaw, ~/.gemini).
//   - Atomic isolated writes: all materialized config, instruction, credential,
//     and skill files are written atomically (temp file + rename) strictly
//     inside MaterializeOptions.BoundaryDir, with 0600 permissions on configs
//     and credentials.
package avm
