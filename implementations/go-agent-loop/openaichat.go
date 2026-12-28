package agentloop

// The OpenAI Chat Completions dialect, streaming: the request a history becomes, and the model result a stream
// becomes. Every OpenAI-compatible server speaks it (Super Router, vLLM, Ollama, ...). Held to Super Chat by
// conformance/agent-loop-replay.v0.json. Images, files, audio, reasoning, retries and the Responses dialect are left
// out, not guessed at.

import (
	"context"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

func stringifyOutput(output any) string {
	if s, ok := output.(string); ok {
		return s
	}
	return Stringify(output)
}

func textParts(parts []any) []string {
	var out []string
	for _, p := range parts {
		if s, ok := Get(p, "text").(string); ok && Str(Get(p, "type")) == "text" {
			out = append(out, s)
		}
	}
	return out
}

func toolResultMessages(parts []any) []any {
	var out []any
	for _, p := range parts {
		if Str(Get(p, "type")) == "tool-result" {
			out = append(out, O("role", "tool", "tool_call_id", Get(p, "callId"), "content", stringifyOutput(Get(p, "output"))))
		}
	}
	return out
}

// ToChatMessages turns a history of typed parts into Chat Completions messages.
func ToChatMessages(messages []any, system string) []any {
	out := []any{}
	if system != "" {
		out = append(out, O("role", "system", "content", system))
	}
	for _, m := range messages {
		parts := Arr(Get(m, "parts"))
		switch Str(Get(m, "role")) {
		case "system":
			if text := strings.Join(textParts(parts), "\n"); text != "" {
				out = append(out, O("role", "system", "content", text))
			}
		case "assistant":
			text := strings.Join(textParts(parts), "")
			var calls []any
			for _, p := range parts {
				if Str(Get(p, "type")) != "tool-call" {
					continue
				}
				arguments := "{}"
				switch in := Get(p, "input").(type) {
				case string:
					arguments = in
				case nil:
				default:
					arguments = Stringify(in)
				}
				calls = append(calls, O("id", Get(p, "callId"), "type", "function", "function", O("name", Get(p, "name"), "arguments", arguments)))
			}
			if text != "" || len(calls) > 0 {
				msg := O("role", "assistant", "content", nil)
				if text != "" {
					msg.Set("content", text)
				}
				if len(calls) > 0 {
					msg.Set("tool_calls", calls)
				}
				out = append(out, msg)
			}
			out = append(out, toolResultMessages(parts)...)
		default:
			out = append(out, toolResultMessages(parts)...)
			var content []any
			for _, t := range textParts(parts) {
				content = append(content, O("type", "text", "text", t))
			}
			if len(content) == 1 {
				out = append(out, O("role", "user", "content", Get(content[0], "text")))
			} else if len(content) > 0 {
				out = append(out, O("role", "user", "content", content))
			}
		}
	}
	return dropOrphanToolCalls(out)
}

// dropOrphanToolCalls: a tool_calls entry with no reply is a 400 at the provider.
func dropOrphanToolCalls(messages []any) []any {
	answered := map[string]bool{}
	for _, m := range messages {
		if Str(Get(m, "role")) == "tool" {
			answered[Str(Get(m, "tool_call_id"))] = true
		}
	}
	out := []any{}
	for _, m := range messages {
		calls := Arr(Get(m, "tool_calls"))
		if len(calls) == 0 {
			out = append(out, m)
			continue
		}
		var kept []any
		for _, c := range calls {
			if id := Str(Get(c, "id")); id != "" && answered[id] {
				kept = append(kept, c)
			}
		}
		switch {
		case len(kept) == len(calls):
			out = append(out, m)
		case len(kept) > 0:
			out = append(out, m.(*Object).Clone().Set("tool_calls", kept))
		default:
			o := m.(*Object).Clone()
			o.Delete("tool_calls")
			if content := Get(o, "content"); content != nil && content != "" {
				out = append(out, o)
			}
		}
	}
	return out
}

// ToolSpec is a tool as the model is told about it. Parameters is JSON Schema.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  any
	Strict      bool
}

// BuildRequest is the body to POST to /chat/completions for a streamed turn.
func BuildRequest(model, system string, messages []any, tools []ToolSpec) *Object {
	body := O("model", model, "messages", ToChatMessages(messages, system))
	if len(tools) > 0 {
		var decls []any
		for _, t := range tools {
			f := O("name", t.Name, "description", t.Description, "parameters", t.Parameters)
			if t.Strict {
				f.Set("strict", true)
			}
			decls = append(decls, O("type", "function", "function", f))
		}
		body.Set("tools", decls).Set("parallel_tool_calls", true).Set("tool_choice", "auto")
	}
	return body.Set("stream", true).Set("stream_options", O("include_usage", true))
}

// ---- server-sent events -----------------------------------------------------------------------------------------

// SSEDecoder takes bytes in any split and gives the data of the events they completed. Only data matters here.
type SSEDecoder struct {
	bytes  []byte
	buffer string
	event  string
	data   []string
}

func incompleteTail(b []byte) int {
	for back := 1; back <= min(len(b), 3); back++ {
		c := b[len(b)-back]
		if c&0xC0 == 0x80 {
			continue
		}
		need := 1
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 2
		case c >= 0xE0 && c <= 0xEF:
			need = 3
		case c >= 0xF0 && c <= 0xF4:
			need = 4
		}
		if need > back {
			return back
		}
		return 0
	}
	return 0
}

// Push feeds the next read of the body.
func (d *SSEDecoder) Push(chunk []byte) []string {
	d.bytes = append(d.bytes, chunk...)
	split := len(d.bytes) - incompleteTail(d.bytes)
	d.buffer += strings.ToValidUTF8(string(d.bytes[:split]), string(utf8.RuneError))
	d.bytes = append([]byte(nil), d.bytes[split:]...)
	return d.lines(false)
}

// Finish: a last line without its end, and an event without its blank line, still count.
func (d *SSEDecoder) Finish() []string {
	d.buffer += strings.ToValidUTF8(string(d.bytes), string(utf8.RuneError))
	d.bytes = nil
	out := d.lines(true)
	if data, ok := d.flush(); ok {
		out = append(out, data)
	}
	return out
}

func (d *SSEDecoder) lines(atEnd bool) []string {
	var out []string
	buf := d.buffer
	offset := 0
	for i := 0; i < len(buf); {
		n := 0
		switch {
		case buf[i] == '\n':
			n = 1
		case buf[i] == '\r' && i+1 < len(buf):
			n = 1
			if buf[i+1] == '\n' {
				n = 2
			}
		case buf[i] == '\r' && atEnd:
			n = 1
		}
		if n == 0 {
			i++
			continue
		}
		if data, ok := d.line(buf[offset:i]); ok {
			out = append(out, data)
		}
		i += n
		offset = i
	}
	rest := buf[offset:]
	if atEnd && rest != "" {
		if data, ok := d.line(rest); ok {
			out = append(out, data)
		}
		rest = ""
	}
	d.buffer = rest
	return out
}

func (d *SSEDecoder) line(line string) (string, bool) {
	if line == "" {
		return d.flush()
	}
	if line[0] == ':' {
		return "", false
	}
	field, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "event":
		d.event = value
	case "data":
		d.data = append(d.data, value)
	}
	return "", false
}

func (d *SSEDecoder) flush() (string, bool) {
	if len(d.data) == 0 && d.event == "" {
		return "", false
	}
	data := strings.Join(d.data, "\n")
	d.data, d.event = nil, ""
	return data, true
}

// ---- the stream becomes a model result --------------------------------------------------------------------------

type pendingCall struct {
	index        int64
	callID, name string
	args         strings.Builder
}

// ChatAccumulator turns Chat Completions chunks into the parts of one assistant message. Calls are correlated by the
// delta's index, never by array position.
type ChatAccumulator struct {
	text   strings.Builder
	calls  []*pendingCall
	finish string
	usage  *Object
	Done   bool
}

func finishFromChat(raw string) string {
	switch raw {
	case "stop", "length":
		return raw
	case "tool_calls", "function_call":
		return "tool-calls"
	case "content_filter":
		return "content-filter"
	}
	return "unknown"
}

func usageFromChat(u any) *Object {
	out := O()
	put := func(key string, v any) {
		if v != nil {
			out.Set(key, v)
		}
	}
	put("inputTokens", Get(u, "prompt_tokens"))
	put("outputTokens", Get(u, "completion_tokens"))
	put("totalTokens", Get(u, "total_tokens"))
	put("cachedInputTokens", Get(u, "prompt_tokens_details", "cached_tokens"))
	put("reasoningTokens", Get(u, "completion_tokens_details", "reasoning_tokens"))
	return out
}

// PushData takes one event's data. A frame that is not JSON is skipped.
func (a *ChatAccumulator) PushData(data string) {
	if a.Done || data == "" {
		return
	}
	if data == "[DONE]" {
		a.Done = true
		return
	}
	chunk, err := Parse(data)
	if err != nil {
		return
	}
	if u, ok := Get(chunk, "usage").(*Object); ok {
		a.usage = usageFromChat(u)
	}
	choice := Get(chunk, "choices", 0)
	if choice == nil {
		return
	}
	if t, ok := Get(choice, "delta", "content").(string); ok {
		a.text.WriteString(t)
	}
	for _, c := range Arr(Get(choice, "delta", "tool_calls")) {
		f, _ := Number(Get(c, "index"))
		index := int64(f)
		var entry *pendingCall
		for _, p := range a.calls {
			if p.index == index {
				entry = p
			}
		}
		if entry == nil {
			entry = &pendingCall{index: index, callID: fmt.Sprintf("call_%d", index)}
			a.calls = append(a.calls, entry)
		}
		if id := Str(Get(c, "id")); id != "" {
			entry.callID = id
		}
		entry.name += Str(Get(c, "function", "name"))
		entry.args.WriteString(Str(Get(c, "function", "arguments")))
	}
	if reason := Str(Get(choice, "finish_reason")); reason != "" {
		a.finish = finishFromChat(reason)
	}
}

// Result: text first, then the calls in the order their first fragment arrived, arguments repaired.
func (a *ChatAccumulator) Result() ModelResult {
	parts := []any{}
	if a.text.Len() > 0 {
		parts = append(parts, O("type", "text", "text", a.text.String()))
	}
	for _, c := range a.calls {
		r := RepairToolArguments(c.args.String())
		p := O("type", "tool-call", "callId", c.callID, "name", c.name, "input", r.Value)
		if r.Repaired {
			p.Set("repaired", true)
		}
		parts = append(parts, p)
	}
	finish := a.finish
	if finish == "" {
		finish = "stop"
		if len(a.calls) > 0 {
			finish = "tool-calls"
		}
	}
	var usage any = O()
	if a.usage != nil {
		usage = a.usage
	}
	return ModelResult{Parts: parts, FinishReason: finish, Usage: usage}
}

// ---- errors -----------------------------------------------------------------------------------------------------

// KindFromStatus names what an HTTP status means.
func KindFromStatus(status int) string {
	switch {
	case status == 401 || status == 403:
		return "auth"
	case status == 429:
		return "rate-limit"
	case status == 408:
		return "timeout"
	case status == 400 || status == 404 || status == 422:
		return "invalid-request"
	case status >= 500:
		return "overloaded"
	}
	return "unknown"
}

// hasGapPair is /a.?b/ over text already lowercased.
func hasGapPair(lower, a, b string) bool {
	for from := 0; ; {
		p := strings.Index(lower[from:], a)
		if p < 0 {
			return false
		}
		after := lower[from+p+len(a):]
		if strings.HasPrefix(after, b) {
			return true
		}
		if _, size := utf8.DecodeRuneInString(after); size > 0 && strings.HasPrefix(after[size:], b) {
			return true
		}
		from += p + len(a)
	}
}

// ErrorFromResponse gives the provider's own message and the kind: from the status, refined by the message.
func ErrorFromResponse(provider string, status int, statusText, body string) (kind, message string) {
	message = strings.TrimSpace(fmt.Sprintf("%s request failed with %d %s", provider, status, statusText))
	if body != "" {
		if parsed, err := Parse(body); err == nil {
			if m := Str(Get(parsed, "error", "message")); m != "" {
				message = m
			}
		} else {
			message = TakeUTF16(body, 500)
		}
	}
	lower := strings.ToLower(message)
	kind = KindFromStatus(status)
	if kind == "invalid-request" && (hasGapPair(lower, "context", "length") || strings.Contains(lower, "maximum context") ||
		strings.Contains(lower, "too many tokens") || strings.Contains(lower, "reduce the length")) {
		kind = "context-length"
	}
	if hasGapPair(lower, "content", "filter") || strings.Contains(lower, "content_policy") || strings.Contains(lower, "safety") {
		kind = "content-filter"
	}
	return kind, message
}

// ---- the provider -----------------------------------------------------------------------------------------------

// HTTPResponse is what a transport answers with. Body is read to its end or until [DONE], then closed.
type HTTPResponse struct {
	Status     int
	StatusText string
	Body       io.ReadCloser
}

// TransportError: Kind is network, timeout or cancelled.
type TransportError struct{ Kind, Message string }

func (e *TransportError) Error() string { return e.Message }

// Transport is where bytes leave the process. The provider never holds a credential: a transport knows where a
// request goes and who signs it.
type Transport interface {
	PostJSON(ctx context.Context, path string, body any) (*HTTPResponse, error)
}

// OpenAIChat is the Chat Completions provider over any transport.
type OpenAIChat struct {
	Transport Transport
	Model     string
	// Provider is named in an error's default message. Default "openai".
	Provider string
}

// Call implements Model.
func (p *OpenAIChat) Call(ctx context.Context, req ModelRequest) (ModelResult, *ModelFailure) {
	provider := p.Provider
	if provider == "" {
		provider = "openai"
	}
	fail := func(kind, message string) (ModelResult, *ModelFailure) {
		if ctx.Err() != nil {
			return ModelResult{}, &ModelFailure{Kind: "cancelled", Message: "Run was cancelled."}
		}
		return ModelResult{}, &ModelFailure{Kind: kind, Message: message}
	}
	res, err := p.Transport.PostJSON(ctx, "/chat/completions", BuildRequest(p.Model, req.System, req.Messages, req.Tools))
	if err != nil {
		if t, ok := err.(*TransportError); ok {
			return fail(t.Kind, t.Message)
		}
		return fail("network", err.Error())
	}
	defer res.Body.Close()
	if res.Status < 200 || res.Status >= 300 {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return fail(ErrorFromResponse(provider, res.Status, res.StatusText, string(text)))
	}
	var sse SSEDecoder
	var acc ChatAccumulator
	buf := make([]byte, 8192)
	for !acc.Done {
		n, err := res.Body.Read(buf)
		if n > 0 {
			for _, data := range sse.Push(buf[:n]) {
				acc.PushData(data)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail("network", err.Error())
		}
	}
	if !acc.Done {
		for _, data := range sse.Finish() {
			acc.PushData(data)
		}
	}
	return acc.Result(), nil
}
