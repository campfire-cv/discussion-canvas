package agent

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// ScriptLine is one timed utterance parsed from a transcript simulation file.
// Format: `[+2.0s] A: we should get a dog`
type ScriptLine struct {
	Delay   time.Duration
	Speaker string
	Text    string
}

var scriptLineRe = regexp.MustCompile(`^\[(?:\+)?([^\]]+)\]\s*(?:([A-Za-z0-9_-]+):\s*)?(.+)$`)

// ParseScript parses transcript lines of the form `[+2.0s] A: we should get a dog`.
// Blank lines and lines starting with `#` are ignored.
func ParseScript(r io.Reader) ([]ScriptLine, error) {
	var out []ScriptLine
	sc := bufio.NewScanner(r)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := scriptLineRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("script line %d: invalid format %q", lineNo, line)
		}
		dur, err := time.ParseDuration(strings.TrimSpace(m[1]))
		if err != nil || dur < 0 {
			return nil, fmt.Errorf("script line %d: invalid duration %q", lineNo, m[1])
		}
		out = append(out, ScriptLine{
			Delay:   dur,
			Speaker: strings.TrimSpace(m[2]),
			Text:    strings.TrimSpace(m[3]),
		})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan script: %w", err)
	}
	return out, nil
}
