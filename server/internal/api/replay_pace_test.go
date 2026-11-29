package api

import (
	"strings"
	"testing"
	"time"
)

func TestSpeechTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want time.Duration
	}{
		{"empty", "", 0},
		{"one word is floored", "Right", 1500 * time.Millisecond},
		{"three words are floored", "Right, go on", 1500 * time.Millisecond},
		// 450 ms a word, once past the floor.
		{"ten words", strings.Repeat("word ", 10), 4500 * time.Millisecond},
		{"thirty words", strings.Repeat("word ", 30), 13500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := speechTime(tc.text); got != tc.want {
				t.Fatalf("speechTime(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestSplitSpoken(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want []string
	}{
		{
			name: "a short line is one piece",
			text: "We should get a dog now that the kids are older.",
			want: []string{"We should get a dog now that the kids are older."},
		},
		{
			name: "short sentences share a piece",
			text: "Yes. Let's do that.",
			want: []string{"Yes. Let's do that."},
		},
		{
			name: "a paragraph breaks at sentence ends",
			text: "The Miniature Poodle barely sheds and it is a genuinely clever dog. " +
				"The French Bulldog sheds far more than people expect. " +
				"Both of them need a vet who knows the breed.",
			want: []string{
				"The Miniature Poodle barely sheds and it is a genuinely clever dog.",
				"The French Bulldog sheds far more than people expect.",
				"Both of them need a vet who knows the breed.",
			},
		},
		{
			// Two clauses that fit together stay together — the cut is only
			// taken where the piece would otherwise be too long to read.
			name: "a long sentence breaks at clause ends",
			text: "If we are honest about the grooming, which runs to sixty euros every six weeks, " +
				"the Poodle is the more expensive dog to keep in Berlin.",
			want: []string{
				"If we are honest about the grooming, which runs to sixty euros every six weeks,",
				"the Poodle is the more expensive dog to keep in Berlin.",
			},
		},
		{
			// "3.4" and "e.g." are not sentence ends, so neither is cut in
			// half and the line gives way at its commas instead.
			name: "decimals and abbreviations do not end a sentence",
			text: "The puppy weighs 3.4 kg at the moment, e.g. about the same as a cat, " +
				"and the breeder says it has another four months of growing to do.",
			want: []string{
				"The puppy weighs 3.4 kg at the moment, e.g. about the same as a cat,",
				"and the breeder says it has another four months of growing to do.",
			},
		},
		{
			// Three pieces is the fewest the limits allow for 34 words, and
			// they come out even rather than filled to 15, 15 and 4.
			name: "unpunctuated text is cut into even pieces",
			text: strings.TrimSpace(strings.Repeat("word ", 34)),
			want: []string{
				strings.TrimSpace(strings.Repeat("word ", 12)),
				strings.TrimSpace(strings.Repeat("word ", 11)),
				strings.TrimSpace(strings.Repeat("word ", 11)),
			},
		},
		{
			// A fragment left by a hard split is not packed onto the clause
			// before it: the commas had already found better cuts.
			name: "a hard-split fragment keeps its own piece",
			text: "So we're thinking about getting a dog, and the main thing is that it has to " +
				"work in a small apartment in Berlin, which rules out a lot of the bigger " +
				"breeds straight away.",
			want: []string{
				"So we're thinking about getting a dog,",
				"and the main thing is that it has",
				"to work in a small apartment in Berlin,",
				"which rules out a lot of the bigger breeds straight away.",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := splitSpoken(tc.text)
			if len(got) != len(tc.want) {
				t.Fatalf("splitSpoken gave %d pieces, want %d:\n%q", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("piece %d = %q, want %q", i, got[i], tc.want[i])
				}
			}
			// Whatever the cut, every word has to survive it.
			if joined := strings.Join(strings.Fields(strings.Join(got, " ")), " "); joined != strings.Join(strings.Fields(tc.text), " ") {
				t.Errorf("pieces do not reassemble into the line: %q", joined)
			}
		})
	}
}

func TestSplitSpokenPiecesStayWithinTheLimits(t *testing.T) {
	// A hard split is the only one guaranteed to respect both limits: a clause
	// that is short in words but long in characters is left whole rather than
	// cut mid-thought. What must hold everywhere is that nothing comes back
	// wildly oversized, and that a tail never arrives alone.
	text := "Right, so where does that leave us on the first-year cost, " +
		"because the Hundesteuer and the Hundehaftpflicht are both annual, " +
		"the grooming is every six weeks, and the puppy classes are a one-off. Okay?"
	pieces := splitSpoken(text)
	if len(pieces) < 2 {
		t.Fatalf("expected the line to be split, got %q", pieces)
	}
	for i, piece := range pieces {
		if words := len(strings.Fields(piece)); words > maxPieceWords+2 {
			t.Errorf("piece %d has %d words, more than the limit allows: %q", i, words, piece)
		}
	}
	if last := len(strings.Fields(pieces[len(pieces)-1])); last <= 2 {
		t.Errorf("last piece is a %d-word stub: %q", last, pieces[len(pieces)-1])
	}
}

func TestParseReplayPacesUntimedLines(t *testing.T) {
	lines, err := parseReplay("A: Should we get a dog?\nB: Yes, and a low-shedding one.")
	if err != nil {
		t.Fatalf("parseReplay: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want two: %+v", len(lines), lines)
	}
	// The first waits only the opening pause; the second waits for the first to
	// be said and then the gap between lines: 0.6 s + (5 words at 450 ms) +
	// 0.8 s.
	if want := 600 * time.Millisecond; lines[0].at != want {
		t.Errorf("first line at %v, want %v", lines[0].at, want)
	}
	if want := 3650 * time.Millisecond; lines[1].at != want {
		t.Errorf("second line at %v, want %v", lines[1].at, want)
	}
	if lines[0].segment.Speaker == nil || *lines[0].segment.Speaker != "A" {
		t.Errorf("speaker not kept: %+v", lines[0].segment)
	}
}

func TestParseReplaySplitsAnUntimedParagraph(t *testing.T) {
	lines, err := parseReplay("A: " + strings.TrimSpace(strings.Repeat("word ", 40)))
	if err != nil {
		t.Fatalf("parseReplay: %v", err)
	}
	if len(lines) < 3 {
		t.Fatalf("a 40-word line became %d segments, want it broken up", len(lines))
	}
	for i, line := range lines {
		if line.segment.Speaker == nil || *line.segment.Speaker != "A" {
			t.Fatalf("piece %d lost its speaker: %+v", i, line.segment)
		}
		if !line.segment.Final {
			t.Fatalf("piece %d is not final: %+v", i, line.segment)
		}
		if i == 0 {
			continue
		}
		// Each piece waits for the one before it to be spoken, then a breath.
		want := lines[i-1].at + speechTime(lines[i-1].segment.Text) + piecePause
		if line.at != want {
			t.Errorf("piece %d at %v, want %v", i, line.at, want)
		}
	}
	// Forty words at 450 ms each is eighteen seconds of speech; the whole line
	// must not land inside a second or two of itself.
	if span := lines[len(lines)-1].at - lines[0].at; span < 12*time.Second {
		t.Errorf("the paragraph plays out over %v, far quicker than it could be said", span)
	}
}

func TestParseReplayKeepsStampedLinesExact(t *testing.T) {
	// A stamped line is staged by hand: not split, not re-paced, however long.
	long := strings.TrimSpace(strings.Repeat("word ", 40))
	lines, err := parseReplay("[+0.5s] A: " + long + "\n[+2s] B: Right.")
	if err != nil {
		t.Fatalf("parseReplay: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want two: %+v", len(lines), lines)
	}
	if lines[0].segment.Text != long {
		t.Errorf("stamped line was split or trimmed: %q", lines[0].segment.Text)
	}
	if lines[0].at != 500*time.Millisecond || lines[1].at != 2500*time.Millisecond {
		t.Errorf("stamped times = %v, %v; want 500ms, 2.5s", lines[0].at, lines[1].at)
	}
}

func TestParseReplayMixesStampedAndUntimedLines(t *testing.T) {
	lines, err := parseReplay("[+1s] A: Four words right here.\nB: Yes.")
	if err != nil {
		t.Fatalf("parseReplay: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want two: %+v", len(lines), lines)
	}
	// The untimed line waits for the stamped one to be spoken, like any other:
	// its own 1 s stamp, then 4 words at 450 ms, then the gap between lines.
	if want := 3600 * time.Millisecond; lines[1].at != want {
		t.Errorf("untimed line after a stamped one at %v, want %v", lines[1].at, want)
	}
}
