// Package runner provides a standalone, reusable execution engine for invoking
// local coding-agent CLIs (Codex, Claude Code, and AGY) with uniform permission
// enforcement, real-time streaming event parsing, idle + hard timeout control,
// Unix process-group cleanup, and argument secret redaction.
//
// Architectural boundary:
//
//   - pkg/runner is an independent optional subpackage with zero dependencies
//     on pkg/avm or any host-specific business domain.
//   - pkg/avm remains a pure configuration and isolated boundary materializer
//     and never imports pkg/runner.
//   - Callers using both packages pass PreparedBoundary / PreparedRun Env and
//     LaunchArgs straight into [Request.ExtraEnv] (or [Request.Env]) and
//     [Request.LaunchArgs].
package runner
