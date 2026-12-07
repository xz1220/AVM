// Package avm exposes AVM's portable Agent specification, open-standard
// Agent Plugins 1.0 loader, isolated runtime boundary materializer, and
// single-turn dynamic plugin overlay as a reusable Go SDK for external hosts.
//
// A host describes an Agent (or Bot) declaratively via [AgentSpec] — loaded
// from YAML with [LoadAgentFile] / [ParseAgentYAML] or constructed in memory —
// and projects it into an isolated per-Agent runtime directory via
// [Materialize]. Optional open-standard Agent Plugins 1.0 directories
// (plugin.json + mcp.json + skills/ + rules/) can be loaded via [LoadPluginDir]
// and overlaid dynamically for a single turn via [PrepareRun] without mutating
// the shared static boundary.
//
// Core guarantees:
//
//   - Inherit-global + per-Agent independent evolution: setting
//     AgentSpec.InheritGlobal = true performs a strictly read-only scan of the
//     user's global runtime environment (skills, MCP servers, and auth
//     credentials), then applies DisabledSkills / DisabledMCP exclusions and
//     overlays local skills and inline MCPServers so each Agent can diverge
//     independently without polluting global state or sibling Agents.
//   - Read-only user home: Materialize and PrepareRun never write to, modify,
//     or delete files inside the user's home directory (~/.codex, ~/.agents,
//     ~/.claude, ~/.openclaw, ~/.gemini).
//   - Atomic isolated writes & single-run cleanup: all materialized config,
//     instruction, credential, plugin, and skill files are written atomically
//     with 0600 permissions on configs and credentials. Single-run overlays
//     created by PrepareRun live in isolated 0700 temporary directories whose
//     Cleanup closure never touches Base.StateDir or Base.SessionsDir.
package avm
