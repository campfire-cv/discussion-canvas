package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

func TestTranscriptReplayReachesAgent(t *testing.T) {
	model := agent.NewScripted(
		agent.Response{ToolCalls: []agent.ToolCall{{ID: "topic", Name: "set_topic", Args: json.RawMessage(`{"title":"Japan","summary":"Seven days in Japan"}`)}}},
		agent.Response{},
	)
	h := newHarness(t, model, nil)
	c := h.dial(t, "")
	c.next() // initial snapshot
	c.sendJSON(`{"type":"transcript.replay.start","script":"[+0.005s] A: We have seven days in Japan.\\\n[+0.010s] B: When do the blossoms peak?"}`)
	c.until(ofType(canvas.EventTopicSet))
	segments := h.eng.RecentSegments(2)
	if len(segments) != 2 {
		t.Fatalf("got %d segments, want two", len(segments))
	}
	for i, want := range []struct {
		ms            int64
		speaker, text string
	}{{5, "A", "We have seven days in Japan."}, {15, "B", "When do the blossoms peak?"}} {
		got := segments[i]
		if !got.Final || got.Speaker == nil || *got.Speaker != want.speaker || got.Text != want.text || got.StartMs != want.ms || got.EndMs != want.ms {
			t.Fatalf("segment %d = %+v, want %+v", i, got, want)
		}
	}
}

func TestTranscriptReplayStopsPendingLines(t *testing.T) {
	h := newHarness(t, nil, &recorder{})
	c := h.dial(t, "")
	c.next()
	c.sendJSON(`{"type":"transcript.replay.start","script":"[+0s] First line\n[+2.0.0s] Bad timing"}`)
	c.expectError(codeReplayInvalid)
	c.sendJSON(`{"type":"transcript.replay.start","script":"[+0s] First line\n[+60s] Pending line"}`)
	c.until(ofType(canvas.EventTranscript))
	other := h.dial(t, "")
	other.next()
	other.sendJSON(`{"type":"audio.start"}`)
	other.expectError(codeAudioBusy)
	c.sendJSON(`{"type":"transcript.replay.stop"}`)
	ev, _ := c.until(func(ev canvas.Event) bool {
		var status canvas.ReplayStatusPayload
		return ev.Type == canvas.EventReplayStatus && json.Unmarshal(ev.Payload, &status) == nil && status.State == "stopped"
	})
	if !ev.Ephemeral {
		t.Fatal("replay status must be private and ephemeral")
	}
	if segments := h.eng.RecentSegments(10); len(segments) != 1 || segments[0].Text != "First line" {
		t.Fatalf("unexpected persisted transcript: %+v", segments)
	}
	other.sendJSON(`{"type":"audio.start"}`)
	other.sendAudio(make([]byte, 3840))
	other.until(ofType(canvas.EventTranscript)) // audio slot becomes available again
}

func TestParseReplayPacesUntimedLinesBySpeech(t *testing.T) {
	lines, err := parseReplay("A: one two three four five six seven eight nine ten\nOk.\n[+0.5s] B: timed line")
	if err != nil {
		t.Fatal(err)
	}
	// The first line waits only the opening pause. Then each line waits for the
	// one before it to be said — ten words at 450 ms, then the beat between
	// lines — and "Ok." is floored at 1.5 s rather than being over in 450 ms.
	// An explicit delay is still kept exactly as written.
	for i, want := range []time.Duration{600 * time.Millisecond, 5900 * time.Millisecond, 6400 * time.Millisecond} {
		if lines[i].at != want {
			t.Fatalf("line %d at %v, want %v", i, lines[i].at, want)
		}
	}
}
