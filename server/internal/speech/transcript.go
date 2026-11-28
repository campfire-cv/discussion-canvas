package speech

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// Transcript files hold one final segment per line:
//
//	[+12.3s] we should get a dog
//
// The time is the segment's start, in seconds from the beginning of the
// audio. Blank lines and lines starting with # are ignored. This is what
// cmd/stt writes and what Script (and cmd/transcript-sim) replay.

var lineRe = regexp.MustCompile(`^\[\+(\d+(?:\.\d+)?)s\]\s*(.*)$`)

// FormatLine renders a segment as one transcript line (no trailing newline).
func FormatLine(seg Segment) string {
	return fmt.Sprintf("[+%.1fs] %s", float64(seg.StartMs)/1000, seg.Text)
}

// ParseLine parses one transcript line into a final segment (ID unset).
func ParseLine(line string) (Segment, error) {
	m := lineRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return Segment{}, fmt.Errorf("transcript line %q: want \"[+1.5s] text\"", line)
	}
	sec, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return Segment{}, fmt.Errorf("transcript line %q: %w", line, err)
	}
	text := strings.TrimSpace(m[2])
	if text == "" {
		return Segment{}, fmt.Errorf("transcript line %q: empty text", line)
	}
	ms := secToMs(sec)
	return Segment{Text: text, StartMs: ms, EndMs: ms, Final: true}, nil
}

// ReadTranscript parses a transcript file.
func ReadTranscript(r io.Reader) ([]Segment, error) {
	var segs []Segment
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		seg, err := ParseLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		segs = append(segs, seg)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read transcript: %w", err)
	}
	return segs, nil
}

// WriteFinal appends seg to w as a transcript line if it is final.
func WriteFinal(w io.Writer, seg Segment) error {
	if !seg.Final {
		return nil
	}
	_, err := fmt.Fprintln(w, FormatLine(seg))
	return err
}
