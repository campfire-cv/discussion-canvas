package agent_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

// isSummaryCall tells the document summary call (no tools) from the slide turn.
func isSummaryCall(history []agent.Message) bool {
	return len(history) > 0 && strings.Contains(history[0].Text, "write the summary")
}

func TestReadDocumentSummarizesAndRunsSlideTurn(t *testing.T) {
	tests := []struct {
		name       string
		doc        agent.Document
		summaryErr error
		wantStatus string
		wantText   string // in the slide turn's prompt
		wantAttach bool
	}{
		{"text document", agent.Document{Name: "notes.md", MIMEType: "text/markdown", Text: "Budget: 40k EUR for Q3", Note: "decide the budget"},
			nil, canvas.DocumentReady, "Budget: 40k EUR for Q3", false},
		{"pdf attached", agent.Document{Name: "report.pdf", MIMEType: "application/pdf", Data: []byte("%PDF-1.7 fake")},
			nil, canvas.DocumentReady, "The document is attached to this message.", true},
		{"summary fails", agent.Document{Name: "notes.txt", MIMEType: "text/plain", Text: "hello"},
			errors.New("model down"), canvas.DocumentFailed, "hello", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := agent.NewScripted()
			model.SetFallback(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
				if isSummaryCall(history) {
					if tc.summaryErr != nil {
						return agent.Response{}, tc.summaryErr
					}
					return agent.Response{Text: "A budget note.\nKey points:\n- 40k EUR"}, nil
				}
				return agent.Response{}, nil // the slide turn: nothing to draw in this test
			})
			eng, loop, _, _ := setupHarness(t, model, agent.RealClock())
			ctx := context.Background()

			ref, err := eng.AddDocument(ctx, canvas.DocumentRef{ID: "d_test1", Name: tc.doc.Name, MimeType: tc.doc.MIMEType, SizeBytes: 10})
			if err != nil {
				t.Fatal(err)
			}
			if ref.Status != canvas.DocumentReading {
				t.Fatalf("status after add = %q, want reading", ref.Status)
			}
			tc.doc.ID = "d_test1"
			select {
			case <-loop.ReadDocument(tc.doc):
			case <-time.After(5 * time.Second):
				t.Fatal("document turn did not finish")
			}

			docs := eng.Documents()
			if len(docs) != 1 || docs[0].Status != tc.wantStatus {
				t.Fatalf("documents = %+v, want one with status %q", docs, tc.wantStatus)
			}
			if tc.wantStatus == canvas.DocumentReady && !strings.Contains(docs[0].Summary, "40k EUR") {
				t.Fatalf("summary = %q", docs[0].Summary)
			}

			var summaryCalls, turnCalls int
			for _, c := range model.Calls() {
				if isSummaryCall(c.History) {
					summaryCalls++
					if len(c.Tools) != 0 {
						t.Error("summary call offered tools")
					}
					continue
				}
				turnCalls++
				first := c.History[0]
				if !strings.Contains(first.Text, "Document dropped on the canvas") || !strings.Contains(first.Text, tc.wantText) {
					t.Errorf("slide turn prompt lacks the document:\n%s", first.Text)
				}
				if tc.doc.Note != "" && !strings.Contains(first.Text, tc.doc.Note) {
					t.Errorf("slide turn prompt lacks the note")
				}
				if got := len(first.Attachments) > 0; got != tc.wantAttach {
					t.Errorf("attachments = %v, want %v", first.Attachments, tc.wantAttach)
				}
				if len(c.Tools) == 0 {
					t.Error("slide turn offered no tools")
				}
			}
			if summaryCalls != 1 || turnCalls != 1 {
				t.Fatalf("summary calls = %d, turn calls = %d, want 1 and 1", summaryCalls, turnCalls)
			}
		})
	}
}

func TestDocumentSummaryReachesLaterTurns(t *testing.T) {
	model := agent.NewScripted()
	model.SetFallback(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		if isSummaryCall(history) {
			return agent.Response{Text: "Standup notes. Key points: ship the beta Friday."}, nil
		}
		return agent.Response{}, nil
	})
	eng, loop, _, _ := setupHarness(t, model, agent.RealClock())
	ctx := context.Background()
	if _, err := eng.AddDocument(ctx, canvas.DocumentRef{ID: "d_x", Name: "standup.txt", MimeType: "text/plain", SizeBytes: 5,
		Images: []canvas.DocumentImage{{AssetID: "a_burndown", Label: "image1.png"}}}); err != nil {
		t.Fatal(err)
	}
	<-loop.ReadDocument(agent.Document{ID: "d_x", Name: "standup.txt", MIMEType: "text/plain", Text: "ship beta friday"})

	loop.OnSegment(canvas.TranscriptSegment{Text: "so what about the beta", Final: true})
	if err := loop.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	calls := model.Calls()
	last := calls[len(calls)-1].History[0].Text
	if strings.Contains(last, "Document dropped on the canvas") {
		t.Fatal("a speech turn was treated as a document turn")
	}
	if !strings.Contains(last, `Document "standup.txt" (d_x)`) || !strings.Contains(last, "ship the beta Friday") {
		t.Fatalf("speech turn context lacks the document summary:\n%s", last)
	}
	if !strings.Contains(last, "a_burndown (image1.png)") {
		t.Fatalf("speech turn context lacks the document's pictures:\n%s", last)
	}
}

// preparingModel records PrepareAttachments calls.
type preparingModel struct {
	*agent.Scripted
	prepared chan []agent.Attachment
}

func (m preparingModel) PrepareAttachments(_ context.Context, atts []agent.Attachment) { m.prepared <- atts }

func TestReadDocumentStartsUploadsAtOnce(t *testing.T) {
	model := preparingModel{Scripted: agent.NewScripted(), prepared: make(chan []agent.Attachment, 1)}
	eng, loop, _, _ := setupHarness(t, model, agent.RealClock())
	if _, err := eng.AddDocument(context.Background(), canvas.DocumentRef{ID: "d_p", Name: "r.pdf", MimeType: "application/pdf", SizeBytes: 3}); err != nil {
		t.Fatal(err)
	}
	pic := []byte("png-bytes")
	done := loop.ReadDocument(agent.Document{ID: "d_p", Name: "r.pdf", MIMEType: "application/pdf", Data: []byte("%PDF"),
		Images: []agent.DocumentImage{{AssetID: "a_1", MIMEType: "image/png", Data: pic, Seen: true}}})
	select {
	case atts := <-model.prepared:
		if len(atts) != 2 || atts[0].MIMEType != "application/pdf" || atts[1].MIMEType != "image/png" {
			t.Errorf("prepared %+v, want the PDF and its picture", atts)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("uploads were not started")
	}
	<-done
}
