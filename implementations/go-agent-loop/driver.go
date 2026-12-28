package agentloop

// The driver does the effects the machine asks for, feeds the answers back, keeps the history and collects the
// events. It also holds the part of the tool layer the model reads: a failed tool becomes a result with a short
// error and a kind, and a failed call that left out required arguments is told which.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ModelRequest is one model call: the history so far and the tools it may use this step.
type ModelRequest struct {
	Step     uint64
	System   string
	Messages []any
	Tools    []ToolSpec
}

// ModelResult holds text and tool-call parts (already repaired), a finish reason and usage.
type ModelResult struct {
	Parts        []any
	FinishReason string
	Usage        any
}

// ModelFailure: Kind is auth, rate-limit, timeout, invalid-request, context-length, content-filter, overloaded,
// network, cancelled or unknown.
type ModelFailure struct {
	Kind    string
	Message string
	Usage   any
}

func (f *ModelFailure) Error() string { return f.Kind + ": " + f.Message }

// Model calls a model.
type Model interface {
	Call(ctx context.Context, request ModelRequest) (ModelResult, *ModelFailure)
}

// ToolDef is a tool the host offers. Side is read, draft, act or confirm (which waits for the person).
type ToolDef struct {
	Spec ToolSpec
	Side string
}

// ToolReturn is what a tool gives when it did not fail. Failure names one it reports itself (denied, ...).
type ToolReturn struct {
	Output  any
	Failure string
}

// ToolError is a failed tool. Without a Kind, one is read from the message.
type ToolError struct{ Kind, Message string }

func (e *ToolError) Error() string { return e.Message }

// Tools run at least once per call and may run in parallel: make them safe for that, and idempotent by callID where
// a resume can run them again.
type Tools interface {
	Execute(ctx context.Context, name string, input any, callID string) (ToolReturn, error)
}

// Person answers a confirm tool's card with { type: submit | cancel | dismiss, value? }.
type Person interface {
	Answer(card any) any
}

// RunSpec is what differs from run to run.
type RunSpec struct {
	RunID    string
	System   string
	Tools    []ToolDef
	MaxSteps uint64
	// StopWhen holds stop conditions as data, see docs/AGENT-LOOP.md rule 7.
	StopWhen    []any
	Interactive bool
	RepeatGuard bool
}

// MachineConfig is the config of the run's LoopMachine.
func (s RunSpec) MachineConfig() *Object {
	tools := []any{}
	for _, t := range s.Tools {
		tools = append(tools, O("name", t.Spec.Name, "side", t.Side))
	}
	c := O("tools", tools, "interactive", s.Interactive, "repeatGuard", s.RepeatGuard)
	if s.MaxSteps > 0 {
		c.Set("maxSteps", s.MaxSteps)
	}
	if len(s.StopWhen) > 0 {
		c.Set("stopWhen", s.StopWhen)
	}
	return c
}

// Specs are the named tools, in the order Super Chat lists them: the same input gives the same request, or prompt
// caching never hits.
func (s RunSpec) Specs(names []any) []ToolSpec {
	var specs []ToolSpec
	for _, t := range s.Tools {
		if slices.Contains(names, any(t.Spec.Name)) {
			specs = append(specs, t.Spec)
		}
	}
	slices.SortStableFunc(specs, func(a, b ToolSpec) int { return LocaleCompare(a.Name, b.Name) })
	return specs
}

// Driver runs a turn.
type Driver struct {
	Model  Model
	Tools  Tools
	Person Person
	Spec   RunSpec
}

// RunOutput holds the events, and the history the model saw at the end.
type RunOutput struct {
	Events  []any
	History []any
}

// Run runs one turn to its run-finish. Cancelling ctx cancels the turn.
func (d *Driver) Run(ctx context.Context, messages []any) (RunOutput, error) {
	machine := NewLoopMachine(d.Spec.MachineConfig())
	out := RunOutput{Events: []any{}, History: slices.Clone(messages)}
	cards := map[string]any{}
	var queue []any
	outcomes := make(chan *Object)
	outstanding := 0
	cancelSent := false
	var next any = O("kind", "start", "runId", d.Spec.RunID, "mode", "stream", "messages", messages)

	feed := func(input any) error {
		step, err := machine.Feed(input)
		if err != nil {
			return err
		}
		for _, e := range step.Events {
			if Str(Get(e, "type")) == "awaiting-user" {
				cards[Str(Get(e, "callId"))] = Get(e, "card")
			}
		}
		out.Events = append(out.Events, step.Events...)
		queue = append(queue, step.Effects...)
		return nil
	}

	for {
		// A cancel goes in before anything else waiting, so that no further step begins.
		if ctx.Err() != nil && !cancelSent && machine.phase != "idle" && machine.phase != "done" {
			cancelSent = true
			if err := feed(O("kind", "cancel")); err != nil {
				return out, err
			}
		}
		if next != nil {
			input := next
			next = nil
			if err := feed(input); err != nil {
				return out, err
			}
		}
		if len(queue) == 0 {
			if outstanding == 0 {
				return out, nil
			}
			select {
			case o := <-outcomes:
				outstanding--
				next = o
			case <-doneUnless(ctx, cancelSent):
			}
			continue
		}
		effect := queue[0]
		queue = queue[1:]
		switch Str(Get(effect, "kind")) {
		case "append":
			out.History = append(out.History, Get(effect, "message"))
		case "call-model":
			step, _ := uintOf(Get(effect, "step"))
			request := ModelRequest{Step: step, System: d.Spec.System, Messages: out.History, Tools: d.Spec.Specs(Arr(Get(effect, "toolNames")))}
			result, failure := d.Model.Call(ctx, request)
			if failure != nil {
				in := O("kind", "model-error", "error", O("kind", failure.Kind, "message", failure.Message))
				if failure.Usage != nil {
					in.Set("usage", failure.Usage)
				}
				next = in
			} else {
				next = O("kind", "model-result", "parts", result.Parts, "finishReason", result.FinishReason, "usage", result.Usage)
			}
		case "run-tool":
			callID, name, input := Str(Get(effect, "callId")), Str(Get(effect, "name")), Get(effect, "input")
			var def *ToolDef
			for i := range d.Spec.Tools {
				if d.Spec.Tools[i].Spec.Name == name {
					def = &d.Spec.Tools[i]
				}
			}
			outstanding++
			go func() { outcomes <- RunTool(ctx, d.Tools, def, name, input, callID) }()
		case "ask-user":
			callID := Str(Get(effect, "callId"))
			// No person to ask is a no.
			var action any = O("type", "cancel")
			if d.Person != nil {
				action = d.Person.Answer(cards[callID])
			}
			next = O("kind", "user-action", "callId", callID, "action", action)
		case "done":
			return out, nil
		}
	}
}

// doneUnless is ctx's done channel, or one that never fires once the cancel has been passed on.
func doneUnless(ctx context.Context, sent bool) <-chan struct{} {
	if sent {
		return nil
	}
	return ctx.Done()
}

// RunTool runs one call and gives the tool-outcome input for the machine. A panic is a failed tool.
func RunTool(ctx context.Context, tools Tools, def *ToolDef, name string, input any, callID string) (in *Object) {
	started := time.Now()
	result, err := func() (r ToolReturn, err error) {
		defer func() {
			if recover() != nil {
				err = &ToolError{Message: fmt.Sprintf("Tool \"%s\" panicked.", name)}
			}
		}()
		return tools.Execute(ctx, name, input, callID)
	}()
	output, failure := result.Output, result.Failure
	if err != nil {
		var te *ToolError
		if !errors.As(err, &te) {
			te = &ToolError{Message: err.Error()}
		}
		output, failure = CompactError(te), "execution-error"
	}
	if def != nil {
		output = ExplainMissingInput(def.Spec, input, output, failure)
	}
	in = O("kind", "tool-outcome", "callId", callID, "output", output, "ms", time.Since(started).Milliseconds())
	if failure != "" {
		in.Set("failure", failure)
	}
	return in
}

// LocaleCompare is a.localeCompare(b) for tool names: punctuation, then digits, then letters, lowercase first.
func LocaleCompare(a, b string) int {
	const punct = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789"
	primary := func(s string) []int {
		var out []int
		for _, c := range s {
			switch i := strings.IndexRune(punct, c); {
			case i >= 0:
				out = append(out, i)
			case c >= 'a' && c <= 'z':
				out = append(out, 100+int(c-'a'))
			case c >= 'A' && c <= 'Z':
				out = append(out, 100+int(c-'A'))
			default:
				out = append(out, 1000+int(c))
			}
		}
		return out
	}
	upper := func(s string) []int {
		var out []int
		for _, c := range s {
			if c >= 'A' && c <= 'Z' {
				out = append(out, 1)
			} else {
				out = append(out, 0)
			}
		}
		return out
	}
	if c := slices.Compare(primary(a), primary(b)); c != 0 {
		return c
	}
	return slices.Compare(upper(a), upper(b))
}

const maxErrorChars, maxDescribed = 400, 200

func kindFromMessage(message string) string {
	m := strings.ToLower(message)
	if strings.Contains(m, "timeout") || strings.Contains(m, "etimedout") || strings.Contains(m, "timed out") {
		return "timeout"
	}
	for _, w := range []string{"fetch failed", "econnreset", "enotfound", "econnrefused", "network", "socket hang up"} {
		if strings.Contains(m, w) {
			return "network"
		}
	}
	return "unknown"
}

// CompactError is what a failed tool becomes in history.
func CompactError(e *ToolError) *Object {
	kind := e.Kind
	if kind == "" {
		kind = kindFromMessage(e.Message)
	}
	return O("error", TakeUTF16(e.Message, maxErrorChars), "kind", kind)
}

func describeProperty(raw any) *Object {
	d := O()
	p, ok := raw.(*Object)
	if !ok {
		return d
	}
	for _, k := range []string{"type", "enum", "minimum", "maximum"} {
		if v, has := p.Lookup(k); has {
			d.Set(k, v)
		}
	}
	if desc, ok := Get(p, "description").(string); ok {
		if cut := TakeUTF16(desc, maxDescribed); cut != desc {
			desc = cut + "…"
		}
		d.Set("description", desc)
	}
	return d
}

// ExplainMissingInput tells a failed call which required arguments it left out. Additive: never on a success.
func ExplainMissingInput(tool ToolSpec, input, output any, failure string) any {
	if failure == "denied" || failure == "timeout" || failure == "not-found" {
		return output
	}
	out, ok := output.(*Object)
	if !ok {
		return output
	}
	_, isError := Get(out, "error").(string)
	failed := failure != "" || (isError && Get(out, "ok") != true)
	_, hasMissing := out.Lookup("missing")
	_, hasExpected := out.Lookup("expected")
	if !failed || hasMissing || hasExpected {
		return output
	}
	given, _ := input.(*Object)
	var missing []any
	expected := O()
	for _, r := range Arr(Get(tool.Parameters, "required")) {
		key := Str(r)
		if v, has := given.Lookup(key); !has || v == nil {
			missing = append(missing, key)
			expected.Set(key, describeProperty(Get(tool.Parameters, "properties", key)))
		}
	}
	if len(missing) == 0 {
		return output
	}
	return out.Clone().Set("missing", missing).Set("expected", expected)
}
