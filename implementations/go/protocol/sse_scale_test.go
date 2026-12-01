// SPDX-License-Identifier: Apache-2.0

package protocol

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// A long frame that arrives a few bytes at a time must cost one pass over it: with a string that was appended to on
// every chunk, 320,000 characters one byte at a time took 19 seconds.
func TestParserLongFrameInSmallChunks(t *testing.T) {
	data := append(append([]byte("data: "), bytes.Repeat([]byte("a"), 1_500_000)...), '\n', '\n')
	p := NewParser(0)
	started := time.Now()
	var frames []Frame
	for i := 0; i < len(data); i += 7 {
		got, err := p.Feed(data[i:min(i+7, len(data))])
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, got...)
	}
	if len(frames) != 1 || frames[0].Data != strings.Repeat("a", 1_500_000) {
		t.Fatalf("got %d frames", len(frames))
	}
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Fatalf("took %v", elapsed)
	}
}

// A blank line split anywhere, in LF or CRLF form, is still found.
func TestParserBlankLineSplitAnywhere(t *testing.T) {
	for _, text := range []string{"data: x\r\n\r\ndata: y\n\n", "data: x\n\ndata: y\r\n\r\n"} {
		for cut := 1; cut < len(text); cut++ {
			p := NewParser(0)
			first, _ := p.Feed([]byte(text[:cut]))
			second, _ := p.Feed([]byte(text[cut:]))
			frames := append(first, second...)
			if len(frames) != 2 || frames[0].Data != "x" || frames[1].Data != "y" {
				t.Fatalf("%q cut at %d: %v", text, cut, frames)
			}
		}
	}
}
