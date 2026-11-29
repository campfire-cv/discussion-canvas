package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
)

const (
	codeReplayInvalid = "replay_invalid"
	codeReplayBusy    = "replay_busy"
	codeReplayFailed  = "replay_failed"
)

var (
	replayDelay   = regexp.MustCompile(`^\[\+(\d+(?:\.\d+)?s)\]`)
	replaySpeaker = regexp.MustCompile(`^([A-Za-z0-9_-]+):(?:\s+|$)`)
)

// terminalEscape matches ANSI escape sequences: OSC (terminated by BEL or ST),
// DCS/SOS/PM/APC strings (terminated by ST), CSI, and two-byte escapes.
var terminalEscape = regexp.MustCompile(
	`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?` +
		`|\x1b[PX^_][^\x1b]*(?:\x1b\\)?` +
		`|\x1b\[[0-?]*[ -/]*[@-~]?` +
		`|\x1b[ -/]*[0-~]?`)

// stripTerminalControls removes ANSI escape sequences and every C0, DEL and C1
// control character from replayed transcript text, keeping newlines (the line
// separator of a script). Tabs become spaces. Transcript text is shown verbatim
// by terminal clients, so control data must not enter the shared transcript.
func stripTerminalControls(s string) string {
	s = terminalEscape.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

type replayLine struct {
	at      time.Duration
	segment speech.Segment
}

// parseReplay turns a pasted script into the segments to commit and when.
//
// A line stamped `[+1.5s]` is committed exactly as written, that long after the
// one before it: a timed script is someone's deliberate staging and nothing here
// second-guesses it. A line without a stamp is treated as speech instead —
// broken into utterance-sized pieces and paced at a speaking rate (see
// `replay_pace.go`), so a pasted conversation plays at about the speed it was
// held at and each piece is on screen as a subtitle for as long as its words
// would take to say.
func parseReplay(script string) ([]replayLine, error) {
	script = stripTerminalControls(script)
	var lines []replayLine
	// Where the last piece was committed, how long it takes to say, and the
	// beat owed before the next untimed piece — a breath inside a line, a
	// longer gap between lines, and the opening pause before the first.
	var elapsed, spoken time.Duration
	pause := openingPause
	for i, raw := range strings.Split(script, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), `\`))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var stamp time.Duration
		timed := false
		if strings.HasPrefix(line, "[+") {
			match := replayDelay.FindStringSubmatch(line)
			if match == nil {
				return nil, fmt.Errorf("line %d: use a delay like [+1.5s]", i+1)
			}
			var err error
			stamp, err = time.ParseDuration(match[1])
			if err != nil {
				return nil, fmt.Errorf("line %d: delay is too large", i+1)
			}
			timed = true
			line = strings.TrimSpace(line[len(match[0]):])
		}
		var speaker *string
		if match := replaySpeaker.FindStringSubmatch(line); match != nil {
			speaker = &match[1]
			line = strings.TrimSpace(line[len(match[0]):])
		}
		if line == "" {
			return nil, fmt.Errorf("line %d: missing transcript text", i+1)
		}
		pieces := []string{line}
		if !timed {
			pieces = splitSpoken(line)
		}
		for n, piece := range pieces {
			// A stamped line waits what it says. An untimed piece waits for the
			// one before it to be said, plus a beat.
			step := stamp
			if !timed {
				step = spoken + pause
				if n > 0 {
					step = spoken + piecePause
				}
			}
			if elapsed+step < elapsed {
				return nil, fmt.Errorf("line %d: delay is too large", i+1)
			}
			elapsed += step
			spoken = speechTime(piece)
			lines = append(lines, replayLine{at: elapsed, segment: speech.Segment{Text: piece, Speaker: speaker, Final: true}})
		}
		pause = linePause
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("paste at least one transcript line")
	}
	return lines, nil
}

type transcriptReplay struct {
	owner  string
	cancel context.CancelFunc
}

func (c *client) startReplay(ctx context.Context, script string) {
	lines, err := parseReplay(script)
	if err != nil {
		c.fail(ctx, codeReplayInvalid, err.Error())
		return
	}
	s := c.sess
	s.mu.Lock()
	if s.replay != nil || s.audio != nil {
		s.mu.Unlock()
		c.fail(ctx, codeReplayBusy, "this session is already receiving audio or replaying a transcript")
		return
	}
	replayCtx, cancel := context.WithCancel(ctx)
	replay := &transcriptReplay{owner: c.id, cancel: cancel}
	s.replay = replay
	s.mu.Unlock()
	go c.playReplay(ctx, replayCtx, replay, lines)
}

func (s *liveSession) stopReplay(clientID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replay != nil && (clientID == "" || s.replay.owner == clientID) {
		s.replay.cancel()
	}
}

func (c *client) playReplay(ctx, replayCtx context.Context, replay *transcriptReplay, lines []replayLine) {
	s := c.sess
	sendStatus := func(state string, completed int) {
		p := canvas.ReplayStatusPayload{State: state, Completed: completed, Total: len(lines)}
		c.send(ctx, c.reply(canvas.EventReplayStatus, p))
	}
	offset := s.eng.TranscriptEndMs()
	started := time.Now()
	completed := 0
	sendStatus("playing", completed)
	err := func() error {
		for _, line := range lines {
			select {
			case <-time.After(time.Until(started.Add(line.at))):
			case <-replayCtx.Done():
				return replayCtx.Err()
			}
			if err := replayCtx.Err(); err != nil {
				return err
			}
			seg := line.segment
			seg.StartMs = offset + line.at.Milliseconds()
			seg.EndMs = seg.StartMs
			// Let the current line finish committing if playback is stopped.
			if err := s.loop.AddSegment(ctx, seg); err != nil {
				return err
			}
			completed++
			if completed < len(lines) {
				sendStatus("playing", completed)
			}
		}
		return nil
	}()
	s.mu.Lock()
	s.replay = nil
	s.mu.Unlock()
	replay.cancel()
	switch {
	case err == nil:
		sendStatus("finished", completed)
	case replayCtx.Err() != nil && err == replayCtx.Err():
		sendStatus("stopped", completed)
	default:
		c.log.Warn("could not commit replay line", "error", err)
		c.fail(ctx, codeReplayFailed, "could not save a transcript line")
	}
}
