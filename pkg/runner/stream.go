package runner

import (
	"os"
	"strings"
	"time"
)

const (
	maxErrorRunes   = 300
	maxSummaryRunes = 240
	maxPayloadRunes = 4000
)

type streamSummary struct {
	Reply      string
	SessionRef string
	Model      string
	Steps      []Step
	Usage      *Usage
	ErrMsg     string
	SawJSON    bool
}

type streamTracker interface {
	OnLine(line string, at time.Time)
	Finalize(stdout, lastMsgPath string) (streamSummary, error)
	ExtractError(stdout string) string
}

func newStreamTracker(engine Engine, onStep func(Step), onSessionRef func(string)) streamTracker {
	switch engine {
	case EngineCodex:
		return newCodexTracker(onStep, onSessionRef)
	case EngineClaude:
		return newClaudeTracker(onStep, onSessionRef)
	default:
		return newAgyTracker(onStep, onSessionRef)
	}
}

func activityMatcherFor(engine Engine) func(string) bool {
	switch engine {
	case EngineCodex:
		return isCodexActivityLine
	case EngineClaude:
		return isClaudeActivityLine
	default:
		return isAgyActivityLine
	}
}

// --- Shared tracker helpers ---

type stepRecorder struct {
	onStep     func(Step)
	onSession  func(string)
	emittedRef string
	steps      []Step
	posByIndex map[int]int
	nextIndex  int
}

func newStepRecorder(onStep func(Step), onSession func(string)) stepRecorder {
	return stepRecorder{
		onStep:     onStep,
		onSession:  onSession,
		posByIndex: make(map[int]int),
	}
}

func (r *stepRecorder) allocIndex() int {
	r.nextIndex++
	return r.nextIndex
}

func (r *stepRecorder) recordSessionRef(ref string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return
	}
	if r.emittedRef == ref {
		return
	}
	r.emittedRef = ref
	if r.onSession != nil {
		r.onSession(ref)
	}
}

// emit records or updates step in r.steps (keyed by step.Index when updateExisting is true)
// and delivers it to r.onStep in real time.
func (r *stepRecorder) emit(step Step, updateExisting bool) {
	if step.Index <= 0 {
		step.Index = r.allocIndex()
	} else if step.Index > r.nextIndex {
		r.nextIndex = step.Index
	}
	if updateExisting {
		if pos, ok := r.posByIndex[step.Index]; ok {
			r.steps[pos] = step
		} else {
			r.posByIndex[step.Index] = len(r.steps)
			r.steps = append(r.steps, step)
		}
	} else {
		r.posByIndex[step.Index] = len(r.steps)
		r.steps = append(r.steps, step)
	}
	if r.onStep != nil {
		r.onStep(step)
	}
}

func (r *stepRecorder) snapshot() []Step {
	if len(r.steps) == 0 {
		return nil
	}
	out := make([]Step, len(r.steps))
	copy(out, r.steps)
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func normalizeUsage(u *Usage) *Usage {
	if u == nil {
		return nil
	}
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.ThinkingTokens == 0 && u.CacheReadTokens == 0 && u.TotalTokens == 0 {
		return nil
	}
	cp := *u
	if cp.TotalTokens == 0 {
		cp.TotalTokens = cp.InputTokens + cp.OutputTokens
	}
	return &cp
}

func readOptionalFile(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func summarizeToolStep(toolName, input string) string {
	in := strings.TrimSpace(input)
	if in == "" {
		return toolName
	}
	// Flatten newlines for single-line summary readability.
	in = strings.Join(strings.Fields(in), " ")
	return truncateRunes(toolName+": "+in, maxSummaryRunes)
}
