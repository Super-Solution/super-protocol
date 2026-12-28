package agentloop

// The shared conformance data of Super Protocol, read from the repository, never copied.

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func read(t *testing.T, name string) any {
	t.Helper()
	data, err := os.ReadFile("../../conformance/" + name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(string(data))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLoopCases(t *testing.T) {
	file := read(t, "agent-loop.v0.json")
	cases := Arr(Get(file, "cases"))
	if len(cases) < 30 {
		t.Fatalf("the file has %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(Str(Get(c, "name")), func(t *testing.T) {
			for _, r := range Arr(Get(c, "requires")) {
				if !slices.Contains([]string{"repeat-guard", "checkpoint"}, Str(r)) {
					t.Fatalf("needs a feature this package does not know: %v", r)
				}
			}
			m := NewLoopMachine(Get(c, "config"))
			for i, step := range Arr(Get(c, "steps")) {
				if Get(step, "fresh") == true {
					m = NewLoopMachine(Get(c, "config"))
				}
				got, err := m.Feed(Get(step, "in"))
				if Get(step, "reject") == true {
					if err == nil || !strings.HasPrefix(err.Error(), "illegal-input") {
						t.Fatalf("step %d: should have been refused, got %v", i, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if !Equal(got.Events, Get(step, "events")) {
					t.Fatalf("step %d events\n got %s\nwant %s", i, Stringify(got.Events), Stringify(Get(step, "events")))
				}
				if !Equal(got.Effects, Get(step, "effects")) {
					t.Fatalf("step %d effects\n got %s\nwant %s", i, Stringify(got.Effects), Stringify(Get(step, "effects")))
				}
			}
		})
	}
}

func TestRepairCases(t *testing.T) {
	file := read(t, "tool-repair.v0.json")
	cases := Arr(Get(file, "repair"))
	if len(cases) < 700 {
		t.Fatalf("the file has %d repair cases", len(cases))
	}
	failed := 0
	for _, c := range cases {
		r := RepairToolArguments(Get(c, "input"))
		got := O("value", r.Value, "repaired", r.Repaired)
		if r.Error != "" {
			got.Set("error", r.Error)
		}
		if !Equal(got, Get(c, "expect")) {
			failed++
			if failed <= 8 {
				t.Errorf("input %s\n got %s\nwant %s", Stringify(Get(c, "input")), Stringify(got), Stringify(Get(c, "expect")))
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d repair cases failed", failed, len(cases))
	}
	for _, c := range Arr(Get(file, "normalize_name")) {
		if got := NormalizeToolName(Str(Get(c, "input"))); got != Str(Get(c, "expect")) {
			t.Errorf("name %q: got %q want %q", Str(Get(c, "input")), got, Str(Get(c, "expect")))
		}
	}
}

// ---- the shadow replay ------------------------------------------------------------------------------------------

type chunked struct {
	chunks [][]byte
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks[0] = c.chunks[0][n:]
	if len(c.chunks[0]) == 0 {
		c.chunks = c.chunks[1:]
	}
	return n, nil
}
func (c *chunked) Close() error { return nil }

type wire struct {
	calls []any
	seen  []any
}

func (w *wire) PostJSON(_ context.Context, path string, body any) (*HTTPResponse, error) {
	n := len(w.seen)
	// Through the wire: what is compared is the bytes that would have been sent.
	sent, err := Parse(Stringify(body))
	if err != nil {
		return nil, err
	}
	w.seen = append(w.seen, O("path", path, "body", sent))
	if n >= len(w.calls) {
		return nil, &TransportError{Kind: "unknown", Message: "more model calls than the scenario has"}
	}
	call := w.calls[n]
	if status, ok := uintOf(Get(call, "status")); ok {
		text, isText := Get(call, "text").(string)
		if !isText {
			text = Stringify(Get(call, "body"))
		}
		return &HTTPResponse{Status: int(status), Body: io.NopCloser(strings.NewReader(text))}, nil
	}
	body2 := &chunked{}
	for _, c := range Arr(Get(call, "chunks")) {
		if s, ok := c.(string); ok {
			body2.chunks = append(body2.chunks, []byte(s))
			continue
		}
		data, err := base64.StdEncoding.DecodeString(Str(Get(c, "b64")))
		if err != nil {
			return nil, err
		}
		body2.chunks = append(body2.chunks, data)
	}
	return &HTTPResponse{Status: 200, StatusText: "OK", Body: body2}, nil
}

type scriptedTools struct {
	mu      sync.Mutex
	scripts map[string][]any
	used    map[string]int
}

func (s *scriptedTools) Execute(_ context.Context, name string, _ any, _ string) (ToolReturn, error) {
	s.mu.Lock()
	script := s.scripts[name]
	i := s.used[name]
	s.used[name]++
	s.mu.Unlock()
	step := script[min(i, len(script)-1)]
	if ms, ok := uintOf(Get(step, "delayMs")); ok {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	if Str(Get(step, "failure")) == "execution-error" {
		return ToolReturn{}, &ToolError{Message: Str(Get(step, "error"))}
	}
	return ToolReturn{Output: Get(step, "output"), Failure: Str(Get(step, "failure"))}, nil
}

type scriptedPerson struct{ actions any }

func (p scriptedPerson) Answer(card any) any { return Get(p.actions, Str(Get(card, "callId"))) }

func TestReplay(t *testing.T) {
	file := read(t, "agent-loop-replay.v0.json")
	scenarios := Arr(Get(file, "scenarios"))
	if len(scenarios) < 25 {
		t.Fatalf("the file has %d scenarios", len(scenarios))
	}
	for _, s := range scenarios {
		t.Run(Str(Get(s, "name")), func(t *testing.T) {
			w := &wire{calls: Arr(Get(s, "calls"))}
			tools := &scriptedTools{scripts: map[string][]any{}, used: map[string]int{}}
			spec := RunSpec{RunID: "run_1", System: Str(Get(s, "system")), StopWhen: Arr(Get(s, "config", "stopWhen")), Interactive: Get(s, "config", "interactive") == true}
			spec.MaxSteps, _ = uintOf(Get(s, "config", "maxSteps"))
			for _, tool := range Arr(Get(s, "tools")) {
				name := Str(Get(tool, "name"))
				tools.scripts[name] = Arr(Get(tool, "script"))
				spec.Tools = append(spec.Tools, ToolDef{Side: Str(Get(tool, "side")),
					Spec: ToolSpec{Name: name, Description: Str(Get(tool, "description")), Parameters: Get(tool, "parameters")}})
			}
			driver := Driver{Model: &OpenAIChat{Transport: w, Model: "test-model"}, Tools: tools, Person: scriptedPerson{Get(s, "actions")}, Spec: spec}
			out, err := driver.Run(context.Background(), Arr(Get(s, "messages")))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range out.Events {
				if Str(Get(e, "type")) == "tool-result" {
					e.(*Object).Set("ms", 0) // a real clock: only its presence is compared
				}
			}
			if !Equal(out.Events, Get(s, "expected", "events")) {
				t.Errorf("events\n got %s\nwant %s", Stringify(out.Events), Stringify(Get(s, "expected", "events")))
			}
			// Byte for byte, key order included.
			if got, want := Stringify(w.seen), Stringify(Get(s, "expected", "requests")); got != want {
				t.Errorf("requests\n got %s\nwant %s", got, want)
			}
		})
	}
}
