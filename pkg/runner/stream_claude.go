package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- Claude Code stream-json tracker ---

type claudeUsagePayload struct {
	InputTokens          int64 `json:"input_tokens"`
	OutputTokens         int64 `json:"output_tokens"`
	CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
}

func (u *claudeUsagePayload) toUsage() *Usage {
	if u == nil {
		return nil
	}
	return normalizeUsage(&Usage{
		InputTokens:     u.InputTokens,
		OutputTokens:    u.OutputTokens,
		CacheReadTokens: u.CacheReadInputTokens,
		TotalTokens:     u.InputTokens + u.OutputTokens,
	})
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type claudeStreamEvent struct {
	Type       string              `json:"type"`
	Subtype    string              `json:"subtype"`
	IsError    bool                `json:"is_error"`
	SessionID  string              `json:"session_id"`
	SessionRef string              `json:"session_ref"`
	Model      string              `json:"model"`
	Result     string              `json:"result"`
	Response   string              `json:"response"`
	Text       string              `json:"text"`
	Error      string              `json:"error"`
	Errors     []string            `json:"errors"`
	Usage      *claudeUsagePayload `json:"usage"`
	Message    *struct {
		ID      string               `json:"id"`
		Model   string               `json:"model"`
		Role    string               `json:"role"`
		Content []claudeContentBlock `json:"content"`
		Usage   *claudeUsagePayload  `json:"usage"`
	} `json:"message"`
}

type claudeToolState struct {
	Index     int
	ToolName  string
	Input     string
	StartedAt time.Time
}

type claudeTracker struct {
	rec               stepRecorder
	sessionRef        string
	model             string
	sawJSON           bool
	lastAssistantText string
	resultEvent       *claudeStreamEvent
	fallbackEvent     *claudeStreamEvent
	errMsg            string
	toolsByID         map[string]claudeToolState
	msgUsage          map[string]Usage
	msgUsageOrder     []string
	finalUsage        *Usage
}

func newClaudeTracker(onStep func(Step), onSessionRef func(string)) *claudeTracker {
	return &claudeTracker{
		rec:       newStepRecorder(onStep, onSessionRef),
		toolsByID: make(map[string]claudeToolState),
		msgUsage:  make(map[string]Usage),
	}
}

func isClaudeActivityLine(rawLine string) bool {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return false
	}
	var probe struct {
		Type       string `json:"type"`
		SessionID  string `json:"session_id"`
		SessionRef string `json:"session_ref"`
	}
	if err := json.Unmarshal([]byte(line), &probe); err != nil {
		return false
	}
	return probe.Type != "" || probe.SessionID != "" || probe.SessionRef != ""
}

func (c *claudeTracker) recordRef(ref string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return
	}
	if c.sessionRef == "" {
		c.sessionRef = ref
	}
	c.rec.recordSessionRef(ref)
}

func (c *claudeTracker) OnLine(rawLine string, at time.Time) {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return
	}
	var ev claudeStreamEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return
	}
	c.sawJSON = true
	c.recordRef(firstNonEmpty(ev.SessionRef, ev.SessionID))
	if m := strings.TrimSpace(ev.Model); m != "" {
		c.model = m
	}

	switch ev.Type {
	case "system":
		c.rec.emit(Step{
			Type:      StepTypeStatus,
			State:     StepStateDone,
			Summary:   firstNonEmpty(ev.Subtype, "system"),
			Timestamp: at,
		}, false)

	case "assistant":
		if ev.Message != nil {
			c.handleAssistantMessage(ev.Message.ID, ev.Message.Model, ev.Message.Content, ev.Message.Usage, at)
		}

	case "user":
		if ev.Message != nil {
			c.handleUserMessage(ev.Message.Content, at)
		}

	case "result":
		cp := ev
		c.resultEvent = &cp
		if u := ev.Usage.toUsage(); u != nil {
			c.finalUsage = u
		}
		if isClaudeErrorEvent(ev) {
			msg := claudeErrorMessage(ev)
			c.errMsg = msg
			c.rec.emit(Step{
				Type:      StepTypeError,
				State:     StepStateDone,
				Summary:   truncateRunes(msg, maxSummaryRunes),
				IsError:   true,
				Timestamp: at,
			}, false)
		}

	default:
		// Flat single-JSON compatibility (e.g. `{"session_id":"...","result":"..."}`).
		cp := ev
		c.fallbackEvent = &cp
		if u := ev.Usage.toUsage(); u != nil {
			c.finalUsage = u
		}
		if isClaudeErrorEvent(ev) {
			msg := claudeErrorMessage(ev)
			c.errMsg = msg
			c.rec.emit(Step{
				Type:      StepTypeError,
				State:     StepStateDone,
				Summary:   truncateRunes(msg, maxSummaryRunes),
				IsError:   true,
				Timestamp: at,
			}, false)
		}
	}
}

func (c *claudeTracker) handleAssistantMessage(msgID, model string, blocks []claudeContentBlock, usage *claudeUsagePayload, at time.Time) {
	if m := strings.TrimSpace(model); m != "" {
		c.model = m
	}
	if u := usage.toUsage(); u != nil {
		key := strings.TrimSpace(msgID)
		if key == "" {
			key = fmt.Sprintf("msg_%d", len(c.msgUsageOrder)+1)
		}
		if _, exists := c.msgUsage[key]; !exists {
			c.msgUsageOrder = append(c.msgUsageOrder, key)
		}
		c.msgUsage[key] = *u
	}

	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			idx := c.rec.allocIndex()
			name := firstNonEmpty(b.Name, "tool")
			inputStr := ""
			if len(b.Input) > 0 && string(b.Input) != "null" {
				inputStr = truncateRunes(string(b.Input), maxPayloadRunes)
			}
			if b.ID != "" {
				c.toolsByID[b.ID] = claudeToolState{
					Index:     idx,
					ToolName:  name,
					Input:     inputStr,
					StartedAt: at,
				}
			}
			c.rec.emit(Step{
				Index:     idx,
				Type:      StepTypeTool,
				State:     StepStateActive,
				ToolName:  name,
				Summary:   summarizeToolStep(name, inputStr),
				Input:     inputStr,
				Timestamp: at,
			}, true)

		case "text":
			text := strings.TrimSpace(b.Text)
			if text != "" {
				c.lastAssistantText = text
				c.rec.emit(Step{
					Type:      StepTypeAgentResponse,
					State:     StepStateDone,
					Summary:   truncateRunes(text, maxSummaryRunes),
					Output:    truncateRunes(text, maxPayloadRunes),
					Timestamp: at,
				}, false)
			}

		case "thinking":
			if text := strings.TrimSpace(b.Thinking); text != "" {
				c.rec.emit(Step{
					Type:      StepTypeStatus,
					State:     StepStateDone,
					Summary:   truncateRunes(text, maxSummaryRunes),
					Timestamp: at,
				}, false)
			}
		}
	}
}

func (c *claudeTracker) handleUserMessage(blocks []claudeContentBlock, at time.Time) {
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		outStr := truncateRunes(decodeClaudeToolResultContent(b.Content), maxPayloadRunes)
		st, found := c.toolsByID[b.ToolUseID]
		if !found {
			c.rec.emit(Step{
				Type:      StepTypeTool,
				State:     StepStateDone,
				ToolName:  "tool",
				Summary:   "tool completed",
				Output:    outStr,
				IsError:   b.IsError,
				Timestamp: at,
			}, false)
			continue
		}
		var durSec float64
		if !st.StartedAt.IsZero() {
			if d := at.Sub(st.StartedAt).Seconds(); d > 0 {
				durSec = d
			}
		}
		c.rec.emit(Step{
			Index:       st.Index,
			Type:        StepTypeTool,
			State:       StepStateDone,
			ToolName:    st.ToolName,
			Summary:     summarizeToolStep(st.ToolName, st.Input),
			Input:       st.Input,
			Output:      outStr,
			IsError:     b.IsError,
			DurationSec: durSec,
			Timestamp:   at,
		}, true)
	}
}

func decodeClaudeToolResultContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		return asStr
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var texts []string
		for _, p := range parts {
			if t := strings.TrimSpace(p.Text); t != "" {
				texts = append(texts, t)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return strings.TrimSpace(string(raw))
}

func isClaudeErrorEvent(ev claudeStreamEvent) bool {
	return ev.IsError ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(ev.Subtype)), "error") ||
		strings.TrimSpace(ev.Error) != "" ||
		len(ev.Errors) > 0
}

func claudeErrorMessage(ev claudeStreamEvent) string {
	var joinedErrors string
	if len(ev.Errors) > 0 {
		joinedErrors = strings.Join(ev.Errors, "; ")
	}
	return firstNonEmpty(ev.Error, joinedErrors, ev.Result, ev.Response, ev.Subtype, "claude reported error")
}

func (c *claudeTracker) effectiveUsage() *Usage {
	if c.finalUsage != nil {
		return normalizeUsage(c.finalUsage)
	}
	if len(c.msgUsage) == 0 {
		return nil
	}
	var sum Usage
	for _, k := range c.msgUsageOrder {
		u := c.msgUsage[k]
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CacheReadTokens += u.CacheReadTokens
		sum.TotalTokens += u.TotalTokens
	}
	return normalizeUsage(&sum)
}

func (c *claudeTracker) ExtractError(stdout string) string {
	if strings.TrimSpace(c.errMsg) != "" {
		return truncateRunes(c.errMsg, maxErrorRunes)
	}
	if c.resultEvent != nil && isClaudeErrorEvent(*c.resultEvent) {
		return truncateRunes(claudeErrorMessage(*c.resultEvent), maxErrorRunes)
	}
	if c.fallbackEvent != nil && isClaudeErrorEvent(*c.fallbackEvent) {
		return truncateRunes(claudeErrorMessage(*c.fallbackEvent), maxErrorRunes)
	}
	raw := strings.TrimSpace(stdout)
	if strings.HasPrefix(raw, "{") {
		var ev claudeStreamEvent
		if json.Unmarshal([]byte(raw), &ev) == nil && isClaudeErrorEvent(ev) {
			return truncateRunes(claudeErrorMessage(ev), maxErrorRunes)
		}
	}
	return ""
}

func (c *claudeTracker) Finalize(stdout, _ string) (streamSummary, error) {
	sum := streamSummary{
		SessionRef: c.sessionRef,
		Model:      c.model,
		Steps:      c.rec.snapshot(),
		Usage:      c.effectiveUsage(),
		ErrMsg:     c.errMsg,
		SawJSON:    c.sawJSON,
	}

	raw := strings.TrimSpace(stdout)
	if raw == "" {
		return sum, errors.New("claude returned empty stdout")
	}

	var doc claudeStreamEvent
	switch {
	case c.resultEvent != nil:
		doc = *c.resultEvent
	case c.fallbackEvent != nil:
		doc = *c.fallbackEvent
	default:
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			if c.lastAssistantText != "" {
				sum.Reply = c.lastAssistantText
				return sum, nil
			}
			return sum, fmt.Errorf("claude invalid json output: %w", err)
		}
		sum.SawJSON = true
	}

	if ref := firstNonEmpty(doc.SessionRef, doc.SessionID); ref != "" {
		sum.SessionRef = ref
	}
	if m := strings.TrimSpace(doc.Model); m != "" {
		sum.Model = m
	}
	if u := doc.Usage.toUsage(); u != nil {
		sum.Usage = u
	}

	if isClaudeErrorEvent(doc) {
		msg := claudeErrorMessage(doc)
		sum.ErrMsg = msg
		return sum, fmt.Errorf("claude cli error: %s", truncateRunes(msg, maxErrorRunes))
	}

	reply := firstNonEmpty(doc.Result, doc.Response, doc.Text, c.lastAssistantText)
	if reply == "" {
		return sum, errors.New("claude output missing result text")
	}
	sum.Reply = reply
	return sum, nil
}
