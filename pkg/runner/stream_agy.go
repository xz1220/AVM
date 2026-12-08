package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- AGY stream-json tracker ---

type agyUsagePayload struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

func (u *agyUsagePayload) toUsage() *Usage {
	if u == nil {
		return nil
	}
	return normalizeUsage(&Usage{
		InputTokens:     u.InputTokens,
		OutputTokens:    u.OutputTokens,
		ThinkingTokens:  u.ThinkingTokens,
		CacheReadTokens: u.CacheReadTokens,
		TotalTokens:     u.TotalTokens,
	})
}

type agyStreamInit struct {
	Model          string `json:"model"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
}

type agyStreamToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
}

type agyStreamStepUpdate struct {
	ConversationID  string             `json:"conversation_id"`
	StepIndex       int                `json:"step_index"`
	State           string             `json:"state"`
	StepType        string             `json:"step_type"`
	ToolName        string             `json:"tool_name"`
	DurationSeconds float64            `json:"duration_seconds"`
	TextDelta       string             `json:"text_delta"`
	Text            string             `json:"text"`
	Error           string             `json:"error"`
	Usage           *agyUsagePayload   `json:"usage"`
	ToolInfo        *agyStreamToolInfo `json:"tool_info"`
}

type agyCLIOutput struct {
	Status           string           `json:"status"`
	Model            string           `json:"model"`
	Response         string           `json:"response"`
	Result           string           `json:"result"`
	Text             string           `json:"text"`
	ConversationID   string           `json:"conversation_id"`
	SessionID        string           `json:"session_id"`
	SessionRef       string           `json:"session_ref"`
	StructuredOutput json.RawMessage  `json:"structured_output"`
	Usage            *agyUsagePayload `json:"usage"`
	FinishedReason   string           `json:"finished_reason"`
	IsError          bool             `json:"is_error"`
	Error            string           `json:"error"`
}

type agyStreamEnvelope struct {
	Event          string               `json:"event"`
	ConversationID string               `json:"conversation_id"`
	Init           *agyStreamInit       `json:"init"`
	StepUpdate     *agyStreamStepUpdate `json:"step_update"`
	Result         *agyCLIOutput        `json:"result"`
}

type agyTracker struct {
	rec           stepRecorder
	model         string
	sessionRef    string
	toolStarted   map[int]time.Time
	seenToolDone  map[int]bool
	stepUsages    map[int]Usage
	finalUsage    *Usage
	sawStream     bool
	sawJSON       bool
	lastResult    *agyCLIOutput
	flatCandidate *agyCLIOutput
	errMsg        string
}

func newAgyTracker(onStep func(Step), onSessionRef func(string)) *agyTracker {
	return &agyTracker{
		rec:          newStepRecorder(onStep, onSessionRef),
		toolStarted:  make(map[int]time.Time),
		seenToolDone: make(map[int]bool),
		stepUsages:   make(map[int]Usage),
	}
}

func isAgyActivityLine(rawLine string) bool {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return false
	}
	var probe struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		SessionID      string `json:"session_id"`
		Status         string `json:"status"`
	}
	if err := json.Unmarshal([]byte(line), &probe); err != nil {
		return false
	}
	return probe.Event != "" || probe.ConversationID != "" || probe.SessionID != "" || probe.Status != ""
}

func (a *agyTracker) recordRef(ref string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return
	}
	if a.sessionRef == "" {
		a.sessionRef = ref
	}
	a.rec.recordSessionRef(ref)
}

func (a *agyTracker) OnLine(rawLine string, at time.Time) {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return
	}
	var env agyStreamEnvelope
	if err := json.Unmarshal([]byte(line), &env); err == nil && env.Event != "" {
		a.sawStream = true
		a.sawJSON = true
		a.handleEnvelope(env, at)
		return
	}
	var flat agyCLIOutput
	if err := json.Unmarshal([]byte(line), &flat); err == nil {
		a.sawJSON = true
		a.flatCandidate = &flat
		a.recordRef(firstNonEmpty(flat.SessionRef, flat.ConversationID, flat.SessionID))
		if m := strings.TrimSpace(flat.Model); m != "" {
			a.model = m
		}
		if u := flat.Usage.toUsage(); u != nil {
			a.finalUsage = u
		}
		if isAgyErrorPayload(flat) {
			msg := firstNonEmpty(flat.Error, flat.Response, flat.Result, flat.Text, "agy reported error")
			a.errMsg = msg
			a.rec.emit(Step{
				Type:      StepTypeError,
				State:     StepStateDone,
				Summary:   truncateRunes(msg, maxSummaryRunes),
				IsError:   true,
				Timestamp: at,
			}, false)
		}
	}
}

func (a *agyTracker) handleEnvelope(env agyStreamEnvelope, at time.Time) {
	a.recordRef(env.ConversationID)
	if env.StepUpdate != nil {
		a.recordRef(env.StepUpdate.ConversationID)
	}
	if env.Result != nil {
		a.recordRef(firstNonEmpty(env.Result.SessionRef, env.Result.ConversationID, env.Result.SessionID))
	}

	switch env.Event {
	case "init":
		if env.Init != nil && strings.TrimSpace(env.Init.Model) != "" {
			a.model = strings.TrimSpace(env.Init.Model)
		}
		a.rec.emit(Step{
			Type:      StepTypeStatus,
			State:     StepStateDone,
			Summary:   "session initialized",
			Timestamp: at,
		}, false)
	case "step_update":
		if env.StepUpdate != nil {
			a.handleStepUpdate(env.StepUpdate, at)
		}
	case "result":
		if env.Result != nil {
			res := *env.Result
			a.lastResult = &res
			if m := strings.TrimSpace(res.Model); m != "" {
				a.model = m
			}
			if u := res.Usage.toUsage(); u != nil {
				a.finalUsage = u
			}
			if isAgyErrorPayload(res) {
				msg := firstNonEmpty(res.Error, res.Response, res.Result, res.Text, "agy reported error status")
				a.errMsg = msg
				a.rec.emit(Step{
					Type:      StepTypeError,
					State:     StepStateDone,
					Summary:   truncateRunes(msg, maxSummaryRunes),
					IsError:   true,
					Timestamp: at,
				}, false)
			}
		}
	}
}

func (a *agyTracker) handleStepUpdate(su *agyStreamStepUpdate, at time.Time) {
	switch su.StepType {
	case "tool":
		a.handleToolStepUpdate(su, at)
	case "agent_response":
		if u := su.Usage.toUsage(); u != nil {
			key := su.StepIndex
			if key <= 0 {
				key = len(a.stepUsages) + 1
			}
			a.stepUsages[key] = *u
		}
		if isAgyTerminalState(su.State) {
			text := firstNonEmpty(su.Text, su.TextDelta)
			a.rec.emit(Step{
				Index:       su.StepIndex,
				Type:        StepTypeAgentResponse,
				State:       StepStateDone,
				Summary:     truncateRunes(text, maxSummaryRunes),
				Output:      truncateRunes(text, maxPayloadRunes),
				DurationSec: su.DurationSeconds,
				Timestamp:   at,
			}, true)
		}
	default:
		if strings.EqualFold(su.State, "ERROR") || strings.EqualFold(su.State, "FAILED") {
			msg := firstNonEmpty(su.Error, su.Text, su.StepType, "step failed")
			a.rec.emit(Step{
				Index:       su.StepIndex,
				Type:        StepTypeError,
				State:       StepStateDone,
				Summary:     truncateRunes(msg, maxSummaryRunes),
				IsError:     true,
				DurationSec: su.DurationSeconds,
				Timestamp:   at,
			}, true)
		}
	}
}

func (a *agyTracker) handleToolStepUpdate(su *agyStreamStepUpdate, at time.Time) {
	toolName := strings.TrimSpace(su.ToolName)
	var inputStr, outputStr string
	if su.ToolInfo != nil {
		if toolName == "" {
			toolName = strings.TrimSpace(su.ToolInfo.Name)
		}
		if len(su.ToolInfo.Parameters) > 0 && string(su.ToolInfo.Parameters) != "null" {
			inputStr = truncateRunes(string(su.ToolInfo.Parameters), maxPayloadRunes)
		}
		outputStr = truncateRunes(su.ToolInfo.Output, maxPayloadRunes)
	}
	if toolName == "" {
		toolName = "tool"
	}

	if strings.EqualFold(su.State, "ACTIVE") {
		if _, exists := a.toolStarted[su.StepIndex]; !exists {
			a.toolStarted[su.StepIndex] = at
		}
		a.rec.emit(Step{
			Index:     su.StepIndex,
			Type:      StepTypeTool,
			State:     StepStateActive,
			ToolName:  toolName,
			Summary:   summarizeToolStep(toolName, inputStr),
			Input:     inputStr,
			Timestamp: at,
		}, true)
		return
	}

	if !isAgyTerminalState(su.State) || a.seenToolDone[su.StepIndex] {
		return
	}
	a.seenToolDone[su.StepIndex] = true

	durSec := su.DurationSeconds
	if durSec <= 0 {
		if startAt, ok := a.toolStarted[su.StepIndex]; ok && !startAt.IsZero() {
			if d := at.Sub(startAt).Seconds(); d > 0 {
				durSec = d
			}
		}
	}
	isErr := strings.EqualFold(su.State, "ERROR") || strings.EqualFold(su.State, "FAILED")
	a.rec.emit(Step{
		Index:       su.StepIndex,
		Type:        StepTypeTool,
		State:       StepStateDone,
		ToolName:    toolName,
		Summary:     summarizeToolStep(toolName, inputStr),
		Input:       inputStr,
		Output:      outputStr,
		IsError:     isErr,
		DurationSec: durSec,
		Timestamp:   at,
	}, true)
}

func isAgyTerminalState(state string) bool {
	return strings.EqualFold(state, "DONE") ||
		strings.EqualFold(state, "ERROR") ||
		strings.EqualFold(state, "FAILED")
}

func isAgyErrorPayload(parsed agyCLIOutput) bool {
	return parsed.IsError ||
		strings.EqualFold(parsed.Status, "error") ||
		strings.EqualFold(parsed.Status, "failed") ||
		strings.TrimSpace(parsed.Error) != ""
}

func (a *agyTracker) effectiveUsage() *Usage {
	if a.finalUsage != nil {
		return normalizeUsage(a.finalUsage)
	}
	if len(a.stepUsages) == 0 {
		return nil
	}
	var sum Usage
	for _, u := range a.stepUsages {
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.ThinkingTokens += u.ThinkingTokens
		sum.CacheReadTokens += u.CacheReadTokens
		sum.TotalTokens += u.TotalTokens
	}
	return normalizeUsage(&sum)
}

func (a *agyTracker) ExtractError(stdout string) string {
	if strings.TrimSpace(a.errMsg) != "" {
		return truncateRunes(a.errMsg, maxErrorRunes)
	}
	if a.lastResult != nil && isAgyErrorPayload(*a.lastResult) {
		return truncateRunes(firstNonEmpty(a.lastResult.Error, a.lastResult.Response, a.lastResult.Result, a.lastResult.Text), maxErrorRunes)
	}
	if a.flatCandidate != nil && isAgyErrorPayload(*a.flatCandidate) {
		return truncateRunes(firstNonEmpty(a.flatCandidate.Error, a.flatCandidate.Response, a.flatCandidate.Result, a.flatCandidate.Text), maxErrorRunes)
	}
	// Fallback single-document JSON parse (pretty-printed JSON spanning multiple lines).
	raw := strings.TrimSpace(stdout)
	if strings.HasPrefix(raw, "{") {
		var flat agyCLIOutput
		if json.Unmarshal([]byte(raw), &flat) == nil && isAgyErrorPayload(flat) {
			return truncateRunes(firstNonEmpty(flat.Error, flat.Response, flat.Result, flat.Text), maxErrorRunes)
		}
	}
	return ""
}

func (a *agyTracker) Finalize(stdout, _ string) (streamSummary, error) {
	sum := streamSummary{
		SessionRef: a.sessionRef,
		Model:      a.model,
		Steps:      a.rec.snapshot(),
		Usage:      a.effectiveUsage(),
		ErrMsg:     a.errMsg,
		SawJSON:    a.sawJSON,
	}

	raw := strings.TrimSpace(stdout)
	if raw == "" {
		return sum, errors.New("agy returned empty stdout")
	}

	var parsed agyCLIOutput
	switch {
	case a.sawStream:
		if a.lastResult == nil {
			return sum, fmt.Errorf("agy stream-json output missing result event (raw=%q)", truncateRunes(raw, 200))
		}
		parsed = *a.lastResult
	case a.flatCandidate != nil:
		parsed = *a.flatCandidate
	default:
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return sum, fmt.Errorf("agy invalid json output: %w", err)
		}
		sum.SawJSON = true
	}

	if ref := firstNonEmpty(parsed.SessionRef, parsed.ConversationID, parsed.SessionID); ref != "" {
		sum.SessionRef = ref
	}
	if m := strings.TrimSpace(parsed.Model); m != "" {
		sum.Model = m
	}
	if u := parsed.Usage.toUsage(); u != nil {
		sum.Usage = u
	}

	if isAgyErrorPayload(parsed) {
		msg := firstNonEmpty(parsed.Error, parsed.Response, parsed.Result, parsed.Text, "agy reported error status")
		sum.ErrMsg = msg
		return sum, fmt.Errorf("agy cli error: %s", truncateRunes(msg, maxErrorRunes))
	}

	reply := firstNonEmpty(parsed.Response, parsed.Result, parsed.Text)
	if reply == "" && len(parsed.StructuredOutput) > 0 && string(parsed.StructuredOutput) != "null" {
		var inner struct {
			Reply      string `json:"reply"`
			SessionRef string `json:"session_ref"`
		}
		if json.Unmarshal(parsed.StructuredOutput, &inner) == nil {
			reply = strings.TrimSpace(inner.Reply)
			if sum.SessionRef == "" && strings.TrimSpace(inner.SessionRef) != "" {
				sum.SessionRef = strings.TrimSpace(inner.SessionRef)
			}
		}
	}
	if reply == "" {
		return sum, errors.New("agy output missing reply text")
	}
	sum.Reply = reply
	return sum, nil
}
