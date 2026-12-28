package agentloop

// Tool-argument repair: the same function as repairToolArguments / normalizeToolName of Super Chat's core, pinned by
// conformance/tool-repair.v0.json. Every fix is syntactic: no argument value is invented. The order of the fixes and
// the quirks of each are part of the contract.

import "strings"

// RepairResult: Repaired when something had to change; Error when nothing could be salvaged and Value is {}.
type RepairResult struct {
	Value    any
	Repaired bool
	Error    string
}

// isJSSpace is what JavaScript's trim() and \s treat as white space (U+FEFF counts, U+0085 does not).
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', 0x0B, 0x0C, '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func jsTrim(s string) string { return strings.TrimFunc(s, isJSSpace) }

func isWord(r rune) bool {
	return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

// outside walks the runes, telling visit whether each is inside a JSON string. Escaped characters are kept as is.
func walkStrings(input string, visit func(i int, r rune, inString bool, out *strings.Builder)) string {
	var out strings.Builder
	inString, escaped := false, false
	for i, r := range []rune(input) {
		if escaped {
			escaped = false
			out.WriteRune(r)
			continue
		}
		if r == '\\' {
			escaped = true
			out.WriteRune(r)
			continue
		}
		if r == '"' {
			inString = !inString
			out.WriteRune(r)
			continue
		}
		visit(i, r, inString, &out)
	}
	return out.String()
}

func escapeControlCharsInStrings(input string) string {
	const hex = "0123456789abcdef"
	return walkStrings(input, func(_ int, r rune, inString bool, out *strings.Builder) {
		if !inString || r >= 0x20 {
			out.WriteRune(r)
			return
		}
		switch r {
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			out.WriteString(`\u00`)
			out.WriteByte(hex[r>>4])
			out.WriteByte(hex[r&0xf])
		}
	})
}

func dropTrailingCommas(input string) string {
	chars := []rune(input)
	return walkStrings(input, func(i int, r rune, inString bool, out *strings.Builder) {
		if !inString && r == ',' {
			j := i + 1
			for j < len(chars) && isJSSpace(chars[j]) {
				j++
			}
			if j < len(chars) && (chars[j] == '}' || chars[j] == ']') {
				return
			}
		}
		out.WriteRune(r)
	})
}

// extractJSONObject returns the outermost balanced {...} out of prose.
func extractJSONObject(input string) (string, bool) {
	chars := []rune(input)
	start := -1
	for i, r := range chars {
		if r == '{' {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	depth, inString, escaped := 0, false, false
	for i := start; i < len(chars); i++ {
		r := chars[i]
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case r == '"':
			inString = !inString
		case inString:
		case r == '{':
			depth++
		case r == '}':
			depth--
			if depth == 0 {
				return string(chars[start : i+1]), true
			}
		}
	}
	return "", false
}

// replaceWord is \bWORD\b, with JavaScript's ASCII-only \b.
func replaceWord(input, word, with string) string {
	chars, w := []rune(input), []rune(word)
	var out strings.Builder
	for i := 0; i < len(chars); {
		end := i + len(w)
		if end <= len(chars) && string(chars[i:end]) == word &&
			(i == 0 || !isWord(chars[i-1])) && (end == len(chars) || !isWord(chars[end])) {
			out.WriteString(with)
			i = end
			continue
		}
		out.WriteRune(chars[i])
		i++
	}
	return out.String()
}

// singleQuotesToDouble is /'([^'\\]*)'(\s*[:,}\]])/g replaced with "$1"$2.
func singleQuotesToDouble(input string) string {
	chars := []rune(input)
	var out strings.Builder
	for i := 0; i < len(chars); {
		if chars[i] == '\'' {
			j := i + 1
			for j < len(chars) && chars[j] != '\'' && chars[j] != '\\' {
				j++
			}
			if j < len(chars) && chars[j] == '\'' {
				m := j + 1
				for m < len(chars) && isJSSpace(chars[m]) {
					m++
				}
				if m < len(chars) && strings.ContainsRune(":,}]", chars[m]) {
					out.WriteByte('"')
					out.WriteString(string(chars[i+1 : j]))
					out.WriteByte('"')
					out.WriteString(string(chars[j+1 : m+1]))
					i = m + 1
					continue
				}
			}
		}
		out.WriteRune(chars[i])
		i++
	}
	return out.String()
}

func bracketed(text string) bool {
	t := strings.Trim(text, " \t\n\r")
	return len(t) > 1 && (t[0] == '{' && t[len(t)-1] == '}' || t[0] == '[' && t[len(t)-1] == ']')
}

// TakeUTF16 is the first n UTF-16 code units of s, never cutting a surrogate pair in two.
func TakeUTF16(s string, n int) string {
	units := 0
	for i, r := range s {
		units++
		if r > 0xFFFF {
			units++
		}
		if units > n {
			return s[:i]
		}
	}
	return s
}

// RepairToolArguments parses a tool's raw arguments, repairing what can be repaired losslessly. When nothing is
// salvageable it gives {}, so that the tool's own validation says something the model can act on.
func RepairToolArguments(raw any) RepairResult {
	var text string
	switch v := raw.(type) {
	case nil:
		return RepairResult{Value: O()}
	case *Object, []any:
		return RepairResult{Value: v}
	case bool:
		return RepairResult{Value: O(), Repaired: true, Error: "Unexpected argument type boolean"}
	case string:
		text = v
	default:
		return RepairResult{Value: O(), Repaired: true, Error: "Unexpected argument type number"}
	}

	trimmed := jsTrim(text)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return RepairResult{Value: O(), Repaired: trimmed != "{}"}
	}
	if parsed, err := Parse(trimmed); err == nil {
		// Double-encoded: valid JSON that yields a string which is itself JSON.
		if inner, ok := parsed.(string); ok {
			if v, err := Parse(inner); err == nil {
				return RepairResult{Value: v, Repaired: true}
			}
			return RepairResult{Value: O("value", inner), Repaired: true}
		}
		return RepairResult{Value: parsed}
	}

	afterFence := trimmed
	if rest, ok := strings.CutPrefix(afterFence, "```"); ok {
		if len(rest) >= 4 && strings.EqualFold(rest[:4], "json") {
			rest = rest[4:]
		}
		afterFence = strings.TrimLeftFunc(rest, isJSSpace)
	}
	defenced := jsTrim(strings.TrimSuffix(afterFence, "```"))
	controlEscaped := escapeControlCharsInStrings(defenced)
	noTrailingCommas := dropTrailingCommas(controlEscaped)
	candidates := []string{
		defenced,
		controlEscaped,
		noTrailingCommas,
		// Python literals, only as standalone words so that "None of the above" survives.
		replaceWord(replaceWord(replaceWord(noTrailingCommas, "True", "true"), "False", "false"), "None", "null"),
		// Single quotes last: the most destructive fix.
		singleQuotesToDouble(noTrailingCommas),
	}
	if extracted, ok := extractJSONObject(defenced); ok {
		again := noTrailingCommas
		if extracted != defenced {
			again = dropTrailingCommas(escapeControlCharsInStrings(extracted))
		}
		candidates = append(candidates, extracted, again)
	}
	tried := map[string]bool{trimmed: true}
	for _, c := range candidates {
		if !bracketed(c) || tried[c] {
			continue
		}
		tried[c] = true
		if parsed, err := Parse(c); err == nil {
			switch parsed.(type) {
			case *Object, []any:
				return RepairResult{Value: parsed, Repaired: true}
			}
		}
	}
	return RepairResult{Value: O(), Repaired: true, Error: "Could not parse tool arguments: " + TakeUTF16(trimmed, 200)}
}

// NormalizeToolName strips the prefixes some routers add to tool names.
func NormalizeToolName(name string) string {
	out := jsTrim(name)
	out = strings.TrimPrefix(out, "functions.")
	out = strings.TrimPrefix(out, "mcp_")
	for _, word := range []string{"default_api", "tool"} {
		if rest, ok := strings.CutPrefix(out, word); ok && (strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, ".")) {
			out = rest[1:]
		}
	}
	return out
}
