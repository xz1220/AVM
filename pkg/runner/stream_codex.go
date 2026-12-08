package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- Codex exec --json tracker ---

type codexJSONItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Text             string          `json:"text"`
	Command          string          `json:"command"`
	AggregatedOutput string          `json:"aggregated_output"`
	ExitCode         *int            `json:"exit_code"`
	Status           string          `json:"status"`
	Query            string          `json:"query"`
	Tool             string          `json:"tool"`
	Server           string          `json:"server"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Changes          []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
}

type codexJSONEvent struct {
	Type      string `json:"type"`
	ThreadID  string `json:"thread_id"`
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
	Item *codexJSONItem `json:"item"`
}

type codexTracker struct {
	rec          stepRecorder
	sessionRef   string
	lastAgentMsg string
	errMsg       string
	sawJSON      bool
	started      map[string]time.Time
	indexByID    map[string]int
	usage        Usage
	hasUsage     bool
}

func newCodexTracker(onStep func(Step), onSessionRef func(string)) *codexTracker {
	return &codexTracker{
		rec:       newStepRecorder(onStep, onSessionRef),
		started:   make(map[string]time.Time),
		indexByID: make(map[string]int),
	}
}

func isCodexActivityLine(rawLine string) bool {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return false
	}
	var probe struct {
		Type      string `json:"type"`
		ThreadID  string `json:"thread_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(line), &probe); err != nil {
		return false
	}
	return probe.Type != "" || probe.ThreadID != "" || probe.SessionID != ""
}

func (c *codexTracker) indexForItem(id string) int {
	if id != "" {
		if idx, ok := c.indexByID[id]; ok {
			return idx
		}
		idx := c.rec.allocIndex()
		c.indexByID[id] = idx
		return idx
	}
	return c.rec.allocIndex()
}

func (c *codexTracker) OnLine(rawLine string, at time.Time) {
	line := strings.TrimSpace(rawLine)
	if line == "" || !strings.HasPrefix(line, "{") {
		return
	}
	var ev codexJSONEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Type == "" {
		return
	}
	c.sawJSON = true
	if tid := firstNonEmpty(ev.ThreadID, ev.SessionID); tid != "" {
		c.sessionRef = tid
		c.rec.recordSessionRef(tid)
	}

	switch ev.Type {
	case "thread.started":
		c.rec.emit(Step{
			Type:      StepTypeStatus,
			State:     StepStateDone,
			Summary:   "thread started",
			Timestamp: at,
		}, false)

	case "item.started":
		if ev.Item != nil {
			c.handleItemStarted(ev.Item, at)
		}

	case "item.completed":
		if ev.Item != nil {
			c.handleItemCompleted(ev.Item, at)
		}

	case "turn.completed":
		if ev.Usage != nil && (ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0 || ev.Usage.CachedInputTokens > 0) {
			c.hasUsage = true
			c.usage.InputTokens += ev.Usage.InputTokens
			c.usage.OutputTokens += ev.Usage.OutputTokens
			c.usage.CacheReadTokens += ev.Usage.CachedInputTokens
			c.usage.TotalTokens = c.usage.InputTokens + c.usage.OutputTokens
		}

	case "error", "turn.failed":
		msg := extractCodexEventError(ev)
		if msg != "" {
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

func (c *codexTracker) handleItemStarted(item *codexJSONItem, at time.Time) {
	if item.ID != "" {
		c.started[item.ID] = at
	}
	toolName, inputStr, ok := codexToolSummary(item)
	if !ok {
		return
	}
	idx := c.indexForItem(item.ID)
	c.rec.emit(Step{
		Index:     idx,
		Type:      StepTypeTool,
		State:     StepStateActive,
		ToolName:  toolName,
		Summary:   summarizeToolStep(toolName, inputStr),
		Input:     truncateRunes(inputStr, maxPayloadRunes),
		Timestamp: at,
	}, true)
}

func (c *codexTracker) handleItemCompleted(item *codexJSONItem, at time.Time) {
	idx := c.indexForItem(item.ID)
	var durSec float64
	if startAt, ok := c.started[item.ID]; ok && !startAt.IsZero() {
		if d := at.Sub(startAt).Seconds(); d > 0 {
			durSec = d
		}
	}

	switch item.Type {
	case "command_execution":
		isErr := item.ExitCode != nil && *item.ExitCode != 0
		out := truncateRunes(item.AggregatedOutput, maxPayloadRunes)
		if isErr {
			out = fmt.Sprintf("exit_code=%d\n%s", *item.ExitCode, out)
		}
		c.rec.emit(Step{
			Index:       idx,
			Type:        StepTypeTool,
			State:       StepStateDone,
			ToolName:    "shell",
			Summary:     summarizeToolStep("shell", item.Command),
			Input:       truncateRunes(item.Command, maxPayloadRunes),
			Output:      out,
			IsError:     isErr,
			DurationSec: durSec,
			Timestamp:   at,
		}, true)

	case "file_change":
		paths := formatCodexFileChanges(item)
		c.rec.emit(Step{
			Index:       idx,
			Type:        StepTypeTool,
			State:       StepStateDone,
			ToolName:    "file_change",
			Summary:     summarizeToolStep("file_change", paths),
			Input:       truncateRunes(paths, maxPayloadRunes),
			Output:      item.Status,
			DurationSec: durSec,
			Timestamp:   at,
		}, true)

	case "mcp_tool_call":
		toolName := firstNonEmpty(item.Tool, "mcp_tool")
		if item.Server != "" {
			toolName = item.Server + "." + toolName
		}
		argsStr := strings.TrimSpace(string(item.Arguments))
		c.rec.emit(Step{
			Index:       idx,
			Type:        StepTypeTool,
			State:       StepStateDone,
			ToolName:    toolName,
			Summary:     summarizeToolStep(toolName, argsStr),
			Input:       truncateRunes(argsStr, maxPayloadRunes),
			Output:      truncateRunes(string(item.Result), maxPayloadRunes),
			DurationSec: durSec,
			Timestamp:   at,
		}, true)

	case "web_search":
		c.rec.emit(Step{
			Index:       idx,
			Type:        StepTypeTool,
			State:       StepStateDone,
			ToolName:    "web_search",
			Summary:     summarizeToolStep("web_search", item.Query),
			Input:       truncateRunes(item.Query, maxPayloadRunes),
			Output:      item.Status,
			DurationSec: durSec,
			Timestamp:   at,
		}, true)

	case "reasoning":
		if strings.TrimSpace(item.Text) != "" {
			c.rec.emit(Step{
				Index:       idx,
				Type:        StepTypeStatus,
				State:       StepStateDone,
				Summary:     truncateRunes(item.Text, maxSummaryRunes),
				DurationSec: durSec,
				Timestamp:   at,
			}, true)
		}

	case "agent_message":
		text := strings.TrimSpace(item.Text)
		if text != "" {
			c.lastAgentMsg = text
			c.rec.emit(Step{
				Index:       idx,
				Type:        StepTypeAgentResponse,
				State:       StepStateDone,
				Summary:     truncateRunes(text, maxSummaryRunes),
				Output:      truncateRunes(text, maxPayloadRunes),
				DurationSec: durSec,
				Timestamp:   at,
			}, true)
		}
	}
}

func codexToolSummary(item *codexJSONItem) (toolName, input string, ok bool) {
	switch item.Type {
	case "command_execution":
		return "shell", item.Command, true
	case "file_change":
		return "file_change", formatCodexFileChanges(item), true
	case "mcp_tool_call":
		name := firstNonEmpty(item.Tool, "mcp_tool")
		if item.Server != "" {
			name = item.Server + "." + name
		}
		return name, strings.TrimSpace(string(item.Arguments)), true
	case "web_search":
		return "web_search", item.Query, true
	default:
		return "", "", false
	}
}

func formatCodexFileChanges(item *codexJSONItem) string {
	var paths []string
	for _, ch := range item.Changes {
		paths = append(paths, fmt.Sprintf("%s:%s", ch.Kind, ch.Path))
	}
	return strings.Join(paths, ", ")
}

func extractCodexEventError(ev codexJSONEvent) string {
	var nested string
	if ev.Error != nil {
		nested = ev.Error.Message
	}
	switch ev.Type {
	case "error":
		return firstNonEmpty(ev.Message, nested)
	case "turn.failed":
		return firstNonEmpty(nested, ev.Message)
	default:
		return ""
	}
}

func (c *codexTracker) ExtractError(_ string) string {
	return truncateRunes(c.errMsg, maxErrorRunes)
}

func (c *codexTracker) Finalize(stdout, lastMsgPath string) (streamSummary, error) {
	var usage *Usage
	if c.hasUsage {
		usage = normalizeUsage(&c.usage)
	}
	sum := streamSummary{
		SessionRef: c.sessionRef,
		Steps:      c.rec.snapshot(),
		Usage:      usage,
		ErrMsg:     c.errMsg,
		SawJSON:    c.sawJSON,
	}

	reply := readOptionalFile(lastMsgPath)
	if reply == "" {
		reply = c.lastAgentMsg
	}
	if reply == "" && !c.sawJSON {
		reply = strings.TrimSpace(stdout)
	}
	if reply == "" {
		if c.errMsg != "" {
			return sum, fmt.Errorf("codex cli error: %s", truncateRunes(c.errMsg, maxErrorRunes))
		}
		return sum, errors.New("codex returned empty output")
	}
	sum.Reply = reply
	return sum, nil
}
