// SPDX-License-Identifier: Apache-2.0

package protocol

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// DefaultMaxFrameBytes is the pending-text limit when none is given.
const DefaultMaxFrameBytes = 2_000_000

// ErrStreamFrameTooLarge means the pending text grew past the limit before a frame ended. Its
// message is the reference's error code.
var ErrStreamFrameTooLarge = errors.New("stream_frame_too_large")

// Frame is one Server-Sent Event.
type Frame struct {
	Event string
	Data  string
}

// Parser is an incremental SSE parser, ported from `parseSSE` in implementations/typescript/src/router.ts. Feed raw bytes
// as they arrive; frames come back as soon as their blank line does. It copes with any chunk
// boundary (including inside a multi-byte character) and with LF or CRLF line ends. The pending
// text is limited to MaxFrameBytes UTF-16 code units, like the reference. Invalid UTF-8 is replaced as the
// WHATWG decoder does (one U+FFFD per maximal ill-formed subsequence). It never logs content.
type Parser struct {
	maxUnits int
	partial  []byte          // an incomplete UTF-8 sequence waiting for its next bytes
	started  bool            // the first decoded text has arrived: only that one may start with a byte order mark
	buffer   strings.Builder // appending to a Builder is amortised; a string would copy everything pending on every chunk
	units    int             // UTF-16 length of buffer
	scanFrom int             // nothing before this offset can start a frame end
}

// NewParser returns a parser limited to maxFrameBytes pending UTF-16 code units; zero or less
// means DefaultMaxFrameBytes.
func NewParser(maxFrameBytes int) *Parser {
	if maxFrameBytes <= 0 {
		maxFrameBytes = DefaultMaxFrameBytes
	}
	return &Parser{maxUnits: maxFrameBytes}
}

// Feed adds bytes and returns the frames they completed.
func (p *Parser) Feed(chunk []byte) ([]Frame, error) {
	data := chunk
	if len(p.partial) > 0 {
		data = append(p.partial, chunk...)
		p.partial = nil
	}
	end := len(data)
	// Hold back an incomplete multi-byte sequence at the end.
	for back := 1; back <= 3 && back <= len(data); back++ {
		if b := data[len(data)-back]; utf8.RuneStart(b) {
			if !utf8.FullRune(data[len(data)-back:]) {
				end = len(data) - back
			}
			break
		}
	}
	if end < len(data) {
		p.partial = append([]byte(nil), data[end:]...)
	}
	p.append(string(data[:end]))
	return p.drain()
}

// Finish flushes the decoder at the end of the stream. A frame without its blank line is dropped.
func (p *Parser) Finish() ([]Frame, error) {
	if len(p.partial) > 0 {
		p.partial = nil
		p.append("�")
	}
	return p.drain()
}

func (p *Parser) append(text string) {
	text = decodeWHATWG(text)
	if !p.started && text != "" {
		// TextDecoder drops a byte order mark at the start of the stream (and only there).
		p.started = true
		text = strings.TrimPrefix(text, "\ufeff")
	}
	p.buffer.WriteString(text)
	for _, r := range text {
		if r >= 0x10000 {
			p.units += 2
		} else {
			p.units++
		}
	}
}

// decodeWHATWG replaces invalid UTF-8 as TextDecoder does: one U+FFFD for each maximal ill-formed subsequence, a lead
// byte plus the continuation bytes that could still have completed it. strings.ToValidUTF8 would give one per run.
func decodeWHATWG(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			b.WriteByte(s[i])
			i++
			continue
		}
		if r, n := utf8.DecodeRuneInString(s[i:]); r != utf8.RuneError || n > 1 {
			b.WriteString(s[i : i+n])
			i += n
			continue
		}
		b.WriteRune(utf8.RuneError)
		i += illFormedLength(s[i:])
	}
	return b.String()
}

// illFormedLength is the length of the maximal subpart of an ill-formed sequence at the start of s (at least 1).
func illFormedLength(s string) int {
	lo, hi := byte(0x80), byte(0xbf) // the range the second byte may take
	need := 0
	switch b := s[0]; {
	case b >= 0xc2 && b <= 0xdf:
		need = 1
	case b >= 0xe0 && b <= 0xef:
		need = 2
		if b == 0xe0 {
			lo = 0xa0
		} else if b == 0xed {
			hi = 0x9f
		}
	case b >= 0xf0 && b <= 0xf4:
		need = 3
		if b == 0xf0 {
			lo = 0x90
		} else if b == 0xf4 {
			hi = 0x8f
		}
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(s); n++ {
		if s[n] < lo || s[n] > hi {
			break
		}
		lo, hi = 0x80, 0xbf
	}
	return n
}

func (p *Parser) drain() ([]Frame, error) {
	if p.units > p.maxUnits {
		return nil, ErrStreamFrameTooLarge
	}
	var frames []Frame
	buf := p.buffer.String()
	offset := 0
	for {
		start, end := blankLine(buf, offset+p.scanFrom)
		if start < 0 {
			break
		}
		if frame, ok := parseFrame(buf[offset:start]); ok {
			frames = append(frames, frame)
		}
		offset = end
		p.scanFrom = 0
	}
	if offset > 0 {
		consumed := buf[:offset]
		for _, r := range consumed {
			if r >= 0x10000 {
				p.units -= 2
			} else {
				p.units--
			}
		}
		rest := buf[offset:]
		p.buffer.Reset()
		p.buffer.WriteString(rest)
	}
	// Nothing before the last few bytes can start a frame end that is still incomplete.
	p.scanFrom = max(p.buffer.Len()-3, 0)
	return frames, nil
}

// blankLine finds the leftmost match of /\r?\n\r?\n/ at or after from, as [start, end), or -1.
func blankLine(s string, from int) (int, int) {
	for from < len(s) {
		i := strings.IndexByte(s[from:], '\n')
		if i < 0 {
			return -1, -1
		}
		p := from + i
		switch {
		case strings.HasPrefix(s[p+1:], "\n"):
			return startOf(s, p), p + 2
		case strings.HasPrefix(s[p+1:], "\r\n"):
			return startOf(s, p), p + 3
		}
		from = p + 1
	}
	return -1, -1
}

func startOf(s string, newline int) int {
	if newline > 0 && s[newline-1] == '\r' {
		return newline - 1
	}
	return newline
}

func parseFrame(frame string) (Frame, bool) {
	event := "message"
	var data []string
	for {
		line, rest, more := strings.Cut(frame, "\n")
		if more {
			line = strings.TrimSuffix(line, "\r")
		}
		if strings.HasPrefix(line, "event:") {
			event = trim(line[len("event:"):])
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(line[len("data:"):], " "))
		}
		if !more {
			break
		}
		frame = rest
	}
	if len(data) == 0 {
		return Frame{}, false
	}
	return Frame{Event: event, Data: strings.Join(data, "\n")}, true
}
