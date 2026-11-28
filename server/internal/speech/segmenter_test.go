package speech

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func seqIDs() func() string {
	n := 0
	return func() string { n++; return fmt.Sprintf("seg_%d", n) }
}

func txt(start float64, w string) Message { return Message{Type: "text", Text: w, StartS: start} }
func end(stop float64) Message            { return Message{Type: "end_text", StopS: stop} }
func eos() Message                        { return Message{Type: "end_of_stream"} }
func step(t, p float64) Message {
	return Message{Type: "step", TotalDurationS: t, VAD: []VAD{{HorizonS: 0.5, InactivityProb: p}, {HorizonS: 1, InactivityProb: p}}}
}

// steps returns steps every 80 ms in [from, to] with the given probability.
func steps(from, to, p float64) []Message {
	var out []Message
	for t := from; t <= to+1e-9; t += 0.08 {
		out = append(out, step(t, p))
	}
	return out
}

func cat(parts ...[]Message) []Message {
	var out []Message
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func runSegmenter(msgs []Message) []Segment {
	s := newSegmenter(StreamOptions{}.withDefaults(), Message{}, seqIDs(), 0)
	var out []Segment
	for _, m := range msgs {
		out = append(out, s.on(m)...)
	}
	return out
}

func finals(segs []Segment) []Segment {
	var out []Segment
	for _, s := range segs {
		if s.Final {
			out = append(out, s)
		}
	}
	return out
}

func TestSegmenter(t *testing.T) {
	// Default lag with no ready info: 0.8 s model delay + 0.4 s margin.
	tests := []struct {
		name string
		msgs []Message
		want []Segment // finals only
	}{
		{
			name: "no words, no segments",
			msgs: cat(steps(0, 1, 0.01), steps(1.08, 3, 0.99), []Message{eos()}),
		},
		{
			name: "end of stream flushes pending words, even without end_text",
			msgs: []Message{step(0, 0.01), txt(0, "hello"), end(0.4), txt(0.4, "there"), eos()},
			want: []Segment{{ID: "seg_1", Text: "hello there", StartMs: 0, EndMs: 400, Final: true}},
		},
		{
			name: "pause splits utterances; segment waits for lag",
			msgs: cat(
				steps(0, 0.96, 0.01), // speaking
				[]Message{txt(0, "we"), end(0.3), txt(0.3, "should"), end(0.8)},
				steps(1.04, 1.04, 0.9), // pause at 1.04 → finalise at ≥ 2.24
				steps(1.12, 2.16, 0.95),
				[]Message{txt(0.8, "which")}, // spoken after the pause, start swallows the silence
				steps(2.24, 2.24, 0.95),      // finalises "we should"
				steps(2.32, 2.80, 0.01),      // speaking again from 2.32
				[]Message{end(2.6), eos()},
			),
			want: []Segment{
				{ID: "seg_1", Text: "we should", StartMs: 0, EndMs: 800, Final: true},
				{ID: "seg_2", Text: "which", StartMs: 2320, EndMs: 2600, Final: true},
			},
		},
		{
			name: "start time comes from the VAD onset inside the first word",
			msgs: cat(
				steps(0, 0.4, 0.01),
				[]Message{txt(0, "dog"), end(0.4)},
				steps(0.48, 2.4, 0.95), // pause at 0.48; dog finalised at 1.68
				steps(2.48, 2.8, 0.01), // onset at 2.48
				[]Message{txt(0.4, "which"), end(2.8), eos()},
			),
			want: []Segment{
				{ID: "seg_1", Text: "dog", StartMs: 0, EndMs: 400, Final: true},
				{ID: "seg_2", Text: "which", StartMs: 2480, EndMs: 2800, Final: true},
			},
		},
		{
			name: "borderline readings between thresholds do not split",
			msgs: cat(
				steps(0, 0.4, 0.01),
				[]Message{txt(0, "a"), end(0.3)},
				steps(0.48, 2, 0.6), // above 0.5, below 0.75: no pause
				[]Message{txt(0.3, "b"), end(1.9), eos()},
			),
			want: []Segment{{ID: "seg_1", Text: "a b", StartMs: 0, EndMs: 1900, Final: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := finals(runSegmenter(tt.msgs))
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("finals:\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestSegmenterNotFinalBeforeLag(t *testing.T) {
	s := newSegmenter(StreamOptions{}.withDefaults(), Message{}, seqIDs(), 0)
	feed := func(ms ...Message) (out []Segment) {
		for _, m := range ms {
			out = append(out, s.on(m)...)
		}
		return out
	}
	feed(step(0, 0.01), txt(0, "hi"), end(0.3), step(0.4, 0.9)) // pause at 0.4
	if got := finals(feed(steps(0.48, 1.52, 0.9)...)); len(got) != 0 {
		t.Fatalf("finalised before 0.4 + 1.2 s: %+v", got)
	}
	if got := finals(feed(step(1.6, 0.9))); len(got) != 1 || got[0].Text != "hi" {
		t.Fatalf("want final 'hi' at 1.6 s, got %+v", got)
	}
}

func TestSegmenterPartialsShareFinalID(t *testing.T) {
	segs := runSegmenter([]Message{step(0, 0.01), txt(0, "one"), end(0.2), txt(0.2, "two"), end(0.4), eos()})
	if len(segs) != 3 {
		t.Fatalf("want 2 partials + 1 final, got %+v", segs)
	}
	for _, s := range segs {
		if s.ID != "seg_1" {
			t.Errorf("segment %+v: want ID seg_1", s)
		}
	}
	if segs[0].Text != "one" || segs[1].Text != "one two" || segs[0].Final || !segs[2].Final {
		t.Errorf("unexpected partials/final: %+v", segs)
	}
}

func TestSegmenterLagFromReady(t *testing.T) {
	s := newSegmenter(StreamOptions{}.withDefaults(), Message{SampleRate: 24000, FrameSize: 1920, DelayInFrames: 5}, seqIDs(), 0)
	if want := 0.4 + finalizeMarginS; s.lag != want {
		t.Errorf("lag = %v, want %v", s.lag, want)
	}
}

// TestSegmenterRecordedTimeline replays messages recorded from the live API
// (sent without trailing silence, hence the truncated last word).
func TestSegmenterRecordedTimeline(t *testing.T) {
	msgs := loadTimeline(t, "testdata/gradium_timeline.txt")
	got := finals(runSegmenter(msgs))
	want := []struct {
		text    string
		startMs int64
	}{
		{"we should get a dog.", 0},
		{"which breeds are good with kids?", 2880},
		{"maybe a golden retriever, or a be", 5900},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d finals, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Text != w.text {
			t.Errorf("final %d text = %q, want %q", i, got[i].Text, w.text)
		}
		if d := got[i].StartMs - w.startMs; d < -300 || d > 300 {
			t.Errorf("final %d (%q) start = %d ms, want ≈ %d", i, got[i].Text, got[i].StartMs, w.startMs)
		}
	}
}

func loadTimeline(t *testing.T, path string) []Message {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var msgs []Message
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, rest, _ := strings.Cut(line, " ")
		num, arg, _ := strings.Cut(rest, " ")
		v, err := strconv.ParseFloat(num, 64)
		if kind != "eos" && err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		switch kind {
		case "step":
			p, err := strconv.ParseFloat(arg, 64)
			if err != nil {
				t.Fatalf("bad line %q: %v", line, err)
			}
			msgs = append(msgs, Message{Type: "step", TotalDurationS: v, VAD: []VAD{{HorizonS: 0.5, InactivityProb: p}}})
		case "text":
			msgs = append(msgs, txt(v, arg))
		case "end":
			msgs = append(msgs, end(v))
		case "eos":
			msgs = append(msgs, eos())
		default:
			t.Fatalf("bad line %q", line)
		}
	}
	return msgs
}
