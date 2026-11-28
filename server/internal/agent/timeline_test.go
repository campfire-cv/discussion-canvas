package agent

import (
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

func TestBuildTimeline(t *testing.T) {
	a := "A"
	seg := func(seq, ms int64, text string) canvas.TranscriptSegment {
		return canvas.TranscriptSegment{Seq: seq, StartMs: ms, Speaker: &a, Text: text, Final: true}
	}
	segs := []canvas.TranscriptSegment{
		seg(1, 0, "let's get a dog"),
		seg(2, 5000, "which breed"),
		seg(9, 65000, "what about cats"),
	}
	vizs := []canvas.Viz{
		{ID: "v_1", Kind: "cards", Title: "Breeds", TopicID: "t_1", Version: 2, CreatedSeq: 4, UpdatedSeq: 6},
		{ID: "v_2", Kind: "bar", Title: "Sizes", TopicID: "t_1", Version: 1, CreatedSeq: 7, UpdatedSeq: 8, Removed: true},
	}

	tests := []struct {
		name        string
		seenSeq     int64
		maxChars    int
		wantEarlier []string
		wantNew     []string
	}{
		{
			name:    "split after seen segment, canvas changes in order",
			seenSeq: 2,
			wantEarlier: []string{
				"[00:00] A: let's get a dog",
				"[00:05] A: which breed",
				`    >> canvas: you created v_1 [cards] "Breeds" (topic t_1)`,
				`    >> canvas: you last changed v_1 (now v2 [cards] "Breeds")`,
				`    >> canvas: you created v_2 [bar] "Sizes" (topic t_1)`,
				`    >> canvas: you removed v_2 "Sizes"`,
			},
			wantNew: []string{"[01:05] A: what about cats"},
		},
		{
			name:     "budget drops oldest seen lines",
			seenSeq:  2,
			maxChars: 130,
			wantEarlier: []string{
				"(4 earlier lines omitted)",
				`    >> canvas: you created v_2 [bar] "Sizes" (topic t_1)`,
				`    >> canvas: you removed v_2 "Sizes"`,
			},
			wantNew: []string{"[01:05] A: what about cats"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			maxChars := tt.maxChars
			if maxChars == 0 {
				maxChars = DefaultTranscriptChars
			}
			earlier, newer, maxSeq := buildTimeline(segs, vizs, tt.seenSeq, maxChars)
			if got, want := strings.Join(earlier, "\n"), strings.Join(tt.wantEarlier, "\n"); got != want {
				t.Errorf("earlier:\n%s\nwant:\n%s", got, want)
			}
			if got, want := strings.Join(newer, "\n"), strings.Join(tt.wantNew, "\n"); got != want {
				t.Errorf("new:\n%s\nwant:\n%s", got, want)
			}
			if maxSeq != 9 {
				t.Errorf("maxSeq = %d, want 9", maxSeq)
			}
		})
	}
}
