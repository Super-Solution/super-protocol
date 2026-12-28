// Package agentloop is the Super libs' agent loop in Go: a state machine with no I/O, the repair of tool arguments
// that runs before it, a driver, one provider (OpenAI Chat Completions) and an HTTP transport.
//
// The rules are in docs/AGENT-LOOP.md of Super Protocol and are pinned by conformance/agent-loop.v0.json,
// conformance/tool-repair.v0.json and conformance/agent-loop-replay.v0.json, which this package's tests read.
package agentloop

import (
	"fmt"
	"slices"
)

// CheckpointVersion is the version of the checkpoint format. A machine refuses a state it does not know.
const CheckpointVersion = 0

// UserDeclined is what the model reads when the person says no.
const UserDeclined = "The user declined."

var usageKeys = []string{"inputTokens", "outputTokens", "totalTokens", "cachedInputTokens", "reasoningTokens"}

// IllegalInput answers nothing the machine asked for. It is a bug in the driver.
type IllegalInput struct{ Why string }

func (e *IllegalInput) Error() string { return "illegal-input: " + e.Why }

// Step is what one input produced, in order.
type Step struct {
	Events  []any
	Effects []any
}

// AddUsage sums two usage objects field by field. A field nobody reported stays absent.
func AddUsage(a, b any) *Object {
	out := O()
	for _, k := range usageKeys {
		x, okx := uintOf(Get(a, k))
		y, oky := uintOf(Get(b, k))
		if okx || oky {
			out.Set(k, x+y)
		}
	}
	return out
}

func usageIsEmpty(u any) bool {
	for _, k := range usageKeys {
		if _, ok := uintOf(Get(u, k)); ok {
			return false
		}
	}
	return true
}

// IsUserDecline says whether an outcome is the person saying no.
func IsUserDecline(output any, failure string) bool {
	o, ok := output.(*Object)
	if !ok {
		return false
	}
	if failure == "denied" && Str(Get(o, "error")) == UserDeclined {
		return true
	}
	return Get(o, "cancelled") == true || Get(o, "response", "cancelled") == true
}

type call struct {
	callID, name string
	input        any
}

func callFrom(v any) call {
	return call{callID: Str(Get(v, "callId")), name: Str(Get(v, "name")), input: Get(v, "input")}
}

func (c call) value() *Object { return O("callId", c.callID, "name", c.name, "input", c.input) }

type outcome struct {
	callID, name string
	output       any
	failure      string
	ms           any
}

func outcomeFrom(v any) outcome {
	return outcome{callID: Str(Get(v, "callId")), name: Str(Get(v, "name")), output: Get(v, "output"), failure: Str(Get(v, "failure")), ms: Get(v, "ms")}
}

// value is the shape used in a checkpoint (with ms).
func (o outcome) value() *Object {
	v := O("callId", o.callID, "name", o.name, "output", o.output, "ms", o.ms)
	if o.failure != "" {
		v.Set("failure", o.failure)
	}
	return v
}

// part is the shape written to history (no ms).
func (o outcome) part() *Object {
	p := O("type", "tool-result", "callId", o.callID, "name", o.name, "output", o.output)
	if o.failure != "" {
		p.Set("failure", o.failure)
	}
	return p
}

type tool struct{ name, side string }

// LoopMachine makes the agent loop's decisions. Feed it inputs; it answers with events and effects.
type LoopMachine struct {
	maxSteps    uint64
	stopWhen    []any
	interactive bool
	repeatGuard bool
	tools       []tool

	phase        string // idle, model, tools, ask, done
	runID        string
	mode         any
	step         uint64
	attempted    uint64
	usage        any
	finishReason string
	stepFinish   string
	cancelled    bool
	calls        []call
	settled      []outcome
	running      []string
	confirmQueue []call
	asking       *call
	streaks      []uint64
	seen         []call
	events       []any
	effects      []any
}

// NewLoopMachine takes the case config of the conformance file: maxSteps?, stopWhen?, interactive?, repeatGuard? and
// tools: [{ name, side }].
func NewLoopMachine(config any) *LoopMachine {
	m := &LoopMachine{
		maxSteps:     8,
		stopWhen:     Arr(Get(config, "stopWhen")),
		interactive:  Get(config, "interactive") == true,
		repeatGuard:  Get(config, "repeatGuard") == true,
		phase:        "idle",
		mode:         "stream",
		usage:        O(),
		finishReason: "unknown",
		stepFinish:   "unknown",
	}
	if n, ok := uintOf(Get(config, "maxSteps")); ok {
		m.maxSteps = n
	}
	m.streaks = make([]uint64, len(m.stopWhen))
	for _, t := range Arr(Get(config, "tools")) {
		m.tools = append(m.tools, tool{name: Str(Get(t, "name")), side: Str(Get(t, "side"))})
	}
	return m
}

func (m *LoopMachine) toolNames() []any {
	names := []any{}
	for _, t := range m.tools {
		names = append(names, t.name)
	}
	return names
}

func (m *LoopMachine) sideOf(name string) (string, bool) {
	for _, t := range m.tools {
		if t.name == name {
			return t.side, true
		}
	}
	return "", false
}

func (m *LoopMachine) outcomeOf(callID string) (outcome, bool) {
	for _, o := range m.settled {
		if o.callID == callID {
			return o, true
		}
	}
	return outcome{}, false
}

func (m *LoopMachine) emit(e *Object)   { m.events = append(m.events, e) }
func (m *LoopMachine) effect(e *Object) { m.effects = append(m.effects, e) }

func illegal(format string, args ...any) (Step, error) {
	return Step{}, &IllegalInput{Why: fmt.Sprintf(format, args...)}
}

// Feed gives the machine one input. An input it cannot accept is refused with *IllegalInput and changes nothing.
func (m *LoopMachine) Feed(input any) (Step, error) {
	m.events, m.effects = []any{}, []any{}
	switch kind := Str(Get(input, "kind")); kind {
	case "start":
		if m.phase != "idle" {
			return illegal("start twice")
		}
		m.runID = Str(Get(input, "runId"))
		m.mode = Get(input, "mode")
		m.emit(O("type", "run-start", "runId", m.runID, "mode", m.mode))
		m.loopTop()
	case "model-result":
		if m.phase != "model" {
			return illegal("model-result with no model call outstanding")
		}
		m.onModelResult(input)
	case "model-error":
		if m.phase != "model" {
			return illegal("model-error with no model call outstanding")
		}
		errKind := Str(Get(input, "error", "kind"))
		if errKind == "" {
			errKind = "unknown"
		}
		m.fail(errKind, Str(Get(input, "error", "message")), Get(input, "usage"))
	case "tool-outcome":
		id := Str(Get(input, "callId"))
		at := slices.Index(m.running, id)
		if at < 0 {
			return illegal("tool-outcome for %s, which is not running", id)
		}
		m.running = slices.Delete(m.running, at, at+1)
		name := ""
		for _, c := range m.calls {
			if c.callID == id {
				name = c.name
				break
			}
		}
		m.settle(outcome{callID: id, name: name, output: Get(input, "output"), failure: Str(Get(input, "failure")), ms: Get(input, "ms")})
		m.advance()
	case "user-action":
		id := Str(Get(input, "callId"))
		if m.phase != "ask" || m.asking == nil || m.asking.callID != id {
			return illegal("user-action for %s, which is not asked", id)
		}
		m.onUserAction(input)
	case "cancel":
		if m.phase == "idle" || m.phase == "done" {
			return illegal("cancel outside a run")
		}
		m.cancelled = true
	case "snapshot":
		if m.phase != "model" && m.phase != "tools" && m.phase != "ask" {
			return illegal("snapshot with nothing in flight")
		}
		m.effect(O("kind", "checkpoint", "state", m.checkpoint()))
	case "resume":
		if m.phase != "idle" {
			return illegal("resume on a machine that has started")
		}
		if err := m.restore(Get(input, "state")); err != nil {
			return Step{}, err
		}
	default:
		return illegal("unknown input kind %s", kind)
	}
	return Step{Events: m.events, Effects: m.effects}, nil
}

func (m *LoopMachine) loopTop() {
	if m.step >= m.maxSteps {
		m.finishRun()
		return
	}
	if m.cancelled {
		m.fail("cancelled", "Run was cancelled.", nil)
		return
	}
	m.attempted++
	m.emit(O("type", "step-start", "step", m.step))
	m.effect(O("kind", "call-model", "step", m.step, "toolNames", m.toolNames()))
	m.phase = "model"
}

func (m *LoopMachine) onModelResult(input any) {
	parts := Arr(Get(input, "parts"))
	if parts == nil {
		parts = []any{}
	}
	usage := Get(input, "usage")
	if usage == nil {
		usage = O()
	}
	m.usage = AddUsage(m.usage, usage)
	for _, p := range parts {
		if Str(Get(p, "type")) == "text" {
			m.emit(O("type", "text-delta", "delta", Get(p, "text")))
		}
	}
	finish := Get(input, "finishReason")
	m.emit(O("type", "usage", "usage", usage))
	m.emit(O("type", "step-finish", "step", m.step, "finishReason", finish, "usage", usage))
	m.stepFinish = "unknown"
	if s := Str(finish); s != "" {
		m.stepFinish = s
	}
	m.effect(O("kind", "append", "message", O("role", "assistant", "parts", parts)))

	m.calls = nil
	var callParts []any
	for _, p := range parts {
		if Str(Get(p, "type")) == "tool-call" {
			callParts = append(callParts, p)
			m.calls = append(m.calls, callFrom(p))
		}
	}
	if len(m.calls) == 0 {
		m.finishReason = m.stepFinish
		m.finishRun()
		return
	}
	for _, p := range callParts {
		ev := O("type", "tool-call", "callId", Get(p, "callId"), "name", Get(p, "name"), "input", Get(p, "input"))
		if Get(p, "repaired") == true {
			ev.Set("repaired", true)
		}
		m.emit(ev)
	}

	m.settled, m.running, m.confirmQueue = nil, nil, nil
	for _, c := range m.calls {
		side, known := m.sideOf(c.name)
		if !known {
			m.settle(outcome{callID: c.callID, name: c.name, failure: "not-found", ms: 0,
				output: O("error", fmt.Sprintf("Unknown tool \"%s\".", c.name), "availableTools", m.toolNames())})
			continue
		}
		if m.repeatGuard {
			if slices.ContainsFunc(m.seen, func(s call) bool { return s.name == c.name && Equal(s.input, c.input) }) {
				m.settle(outcome{callID: c.callID, name: c.name, failure: "denied", ms: 0,
					output: O("error", fmt.Sprintf("Repeated call: \"%s\" was already called with the same input in this run. Use that result or change the arguments.", c.name))})
				continue
			}
			m.seen = append(m.seen, c)
		}
		if side == "confirm" {
			m.confirmQueue = append(m.confirmQueue, c)
		} else {
			m.run(c)
		}
	}
	m.phase = "tools"
	m.advance()
}

func (m *LoopMachine) run(c call) {
	m.effect(O("kind", "run-tool", "callId", c.callID, "name", c.name, "input", c.input))
	m.running = append(m.running, c.callID)
}

func (m *LoopMachine) settle(o outcome) {
	ev := O("type", "tool-result", "callId", o.callID, "name", o.name, "output", o.output, "ms", o.ms)
	if o.failure != "" {
		ev.Set("failure", o.failure)
	}
	m.emit(ev)
	m.settled = append(m.settled, o)
}

// advance: everything runs first, confirm tools one at a time after, then the step ends.
func (m *LoopMachine) advance() {
	if len(m.running) > 0 {
		return
	}
	for len(m.confirmQueue) > 0 {
		next := m.confirmQueue[0]
		m.confirmQueue = m.confirmQueue[1:]
		if !m.interactive {
			m.settle(outcome{callID: next.callID, name: next.name, failure: "denied", ms: 0,
				output: O("error", fmt.Sprintf("\"%s\" needs the user's approval and this host cannot ask for it.", next.name))})
			continue
		}
		m.ask(next)
		return
	}
	m.endStep()
}

func (m *LoopMachine) ask(next call) {
	m.emit(O("type", "awaiting-user", "callId", next.callID,
		"card", O("id", "approval:"+next.callID, "callId", next.callID, "spec", O("kind", "confirm", "tool", next.name, "input", next.input))))
	m.effect(O("kind", "ask-user", "callId", next.callID))
	m.asking = &next
	m.phase = "ask"
}

func (m *LoopMachine) onUserAction(input any) {
	callID := Str(Get(input, "callId"))
	action := Get(input, "action")
	asked := *m.asking
	m.asking = nil
	m.emit(O("type", "user-responded", "callId", callID, "action", action))
	kind := Str(Get(action, "type"))
	o, _ := action.(*Object)
	value, has := o.Lookup("value")
	approved := kind != "cancel" && kind != "dismiss" && (!has || Get(value, "confirmed") == true)
	m.phase = "tools"
	if approved {
		m.run(asked)
		return
	}
	m.settle(outcome{callID: callID, name: asked.name, failure: "denied", ms: 0, output: O("error", UserDeclined)})
	m.advance()
}

func (m *LoopMachine) endStep() {
	var ordered []outcome
	parts := []any{}
	for _, c := range m.calls {
		if o, ok := m.outcomeOf(c.callID); ok {
			ordered = append(ordered, o)
			parts = append(parts, o.part())
		}
	}
	m.effect(O("kind", "append", "message", O("role", "tool", "parts", parts)))
	m.step++
	m.finishReason = m.stepFinish
	if m.shouldStop(ordered) {
		m.finishReason = "stop"
		m.finishRun()
		return
	}
	m.loopTop()
}

// shouldStop evaluates the conditions in order and the first true one wins.
func (m *LoopMachine) shouldStop(outcomes []outcome) bool {
	for i, c := range m.stopWhen {
		hit := false
		switch Str(Get(c, "kind")) {
		case "stepCountIs":
			n, _ := uintOf(Get(c, "n"))
			hit = m.step >= n
		case "afterTool":
			for _, o := range outcomes {
				if o.failure == "" && slices.Contains(Arr(Get(c, "names")), any(o.name)) {
					hit = true
				}
			}
		case "tokenBudgetExceeded":
			total, ok := uintOf(Get(m.usage, "totalTokens"))
			if !ok {
				in, _ := uintOf(Get(m.usage, "inputTokens"))
				out, _ := uintOf(Get(m.usage, "outputTokens"))
				total = in + out
			}
			max, ok := uintOf(Get(c, "maxTotal"))
			hit = ok && total >= max
		case "consecutiveFailures":
			all := len(outcomes) > 0
			for _, o := range outcomes {
				all = all && o.failure != ""
			}
			if all {
				m.streaks[i]++
			} else {
				m.streaks[i] = 0
			}
			n, ok := uintOf(Get(c, "n"))
			hit = ok && m.streaks[i] >= n
		case "userDeclined":
			for _, o := range outcomes {
				hit = hit || IsUserDecline(o.output, o.failure)
			}
		}
		if hit {
			return true
		}
	}
	return false
}

func (m *LoopMachine) finishRun() {
	if m.step >= m.maxSteps && m.finishReason == "tool-calls" {
		m.emit(O("type", "message", "parts", []any{O("type", "notice", "code", "step-limit", "steps", m.maxSteps)}))
	}
	m.emit(O("type", "run-finish", "runId", m.runID, "finishReason", m.finishReason, "usage", m.usage, "steps", m.attempted))
	m.effect(O("kind", "done"))
	m.phase = "done"
}

func (m *LoopMachine) fail(kind, message string, usage any) {
	if usage != nil && !usageIsEmpty(usage) {
		m.usage = AddUsage(m.usage, usage)
		m.emit(O("type", "usage", "usage", usage))
	}
	m.emit(O("type", "error", "error", O("kind", kind, "message", message), "recoverable", false))
	reason := "error"
	if kind == "cancelled" {
		reason = "cancelled"
	}
	m.emit(O("type", "run-finish", "runId", m.runID, "finishReason", reason, "usage", m.usage, "steps", m.attempted))
	m.effect(O("kind", "done"))
	m.phase = "done"
}

// checkpoint is everything a new process needs to carry on. The cancel flag belongs to the driver.
func (m *LoopMachine) checkpoint() *Object {
	streaks := []any{}
	for _, n := range m.streaks {
		streaks = append(streaks, n)
	}
	seen := []any{}
	for _, s := range m.seen {
		seen = append(seen, O("name", s.name, "input", s.input))
	}
	s := O("v", CheckpointVersion, "runId", m.runID, "mode", m.mode, "step", m.step, "attempted", m.attempted,
		"usage", m.usage, "streaks", streaks, "seen", seen, "phase", m.phase)
	if m.phase == "model" {
		return s
	}
	calls, results, approved := []any{}, []any{}, []any{}
	for _, c := range m.calls {
		calls = append(calls, c.value())
		if side, _ := m.sideOf(c.name); side == "confirm" && slices.Contains(m.running, c.callID) {
			approved = append(approved, c.callID)
		}
	}
	for _, o := range m.settled {
		results = append(results, o.value())
	}
	s.Set("stepFinish", m.stepFinish).Set("calls", calls).Set("results", results).Set("approved", approved)
	if m.phase == "ask" && m.asking != nil {
		s.Set("asking", m.asking.callID)
	}
	return s
}

// restore rebuilds the state and re-issues whatever the snapshot was waiting for. Tools run at least once.
func (m *LoopMachine) restore(state any) error {
	refuse := func(format string, args ...any) error { return &IllegalInput{Why: fmt.Sprintf(format, args...)} }
	if v, ok := uintOf(Get(state, "v")); !ok || v != CheckpointVersion {
		return refuse("a checkpoint of version %s", Stringify(Get(state, "v")))
	}
	phase := Str(Get(state, "phase"))
	if phase != "model" && phase != "tools" && phase != "ask" {
		return refuse("a checkpoint in phase %s", phase)
	}
	asking := Str(Get(state, "asking"))
	if phase == "ask" && !slices.ContainsFunc(Arr(Get(state, "calls")), func(c any) bool { return Str(Get(c, "callId")) == asking }) {
		return refuse("a checkpoint that is asking about a call it does not have")
	}
	m.runID = Str(Get(state, "runId"))
	m.mode = Get(state, "mode")
	m.step, _ = uintOf(Get(state, "step"))
	m.attempted, _ = uintOf(Get(state, "attempted"))
	m.usage = Get(state, "usage")
	streaks := Arr(Get(state, "streaks"))
	m.streaks = make([]uint64, len(m.stopWhen))
	for i := range m.streaks {
		if i < len(streaks) {
			m.streaks[i], _ = uintOf(streaks[i])
		}
	}
	m.seen = nil
	for _, s := range Arr(Get(state, "seen")) {
		m.seen = append(m.seen, callFrom(s))
	}
	m.cancelled = false

	if phase == "model" {
		m.phase = "model"
		m.effect(O("kind", "call-model", "step", m.step, "toolNames", m.toolNames()))
		return nil
	}

	m.stepFinish = "unknown"
	if s := Str(Get(state, "stepFinish")); s != "" {
		m.stepFinish = s
	}
	m.calls, m.settled, m.running, m.confirmQueue, m.asking = nil, nil, nil, nil, nil
	for _, c := range Arr(Get(state, "calls")) {
		m.calls = append(m.calls, callFrom(c))
	}
	for _, o := range Arr(Get(state, "results")) {
		m.settled = append(m.settled, outcomeFrom(o))
	}
	approved := Arr(Get(state, "approved"))
	m.phase = "tools"
	var asked *call
	for _, c := range m.calls {
		if _, done := m.outcomeOf(c.callID); done {
			continue
		}
		if phase == "ask" && c.callID == asking {
			c := c
			asked = &c
			continue
		}
		if side, _ := m.sideOf(c.name); side == "confirm" && !slices.Contains(approved, any(c.callID)) {
			m.confirmQueue = append(m.confirmQueue, c)
		} else {
			m.run(c)
		}
	}
	if phase == "ask" {
		if asked == nil {
			for _, c := range m.calls {
				if c.callID == asking {
					c := c
					asked = &c
				}
			}
		}
		m.ask(*asked)
		return nil
	}
	m.advance()
	return nil
}
