package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/prompts"
)

// DefaultDocumentTurnTimeout bounds a document turn: it plans and launches
// more slides than a spoken turn.
const DefaultDocumentTurnTimeout = 2 * time.Minute

// Document is a file a participant dropped on the canvas, ready for the model:
// either its extracted Text, or Data the model reads natively (a PDF).
type Document struct {
	ID       string // the canvas document id (canvas.DocumentRef.ID)
	Name     string
	MIMEType string
	Note     string
	// Text is the document's text, for formats the server extracts. Empty when
	// Data is attached instead.
	Text      string
	Truncated bool // Text was cut to fit
	// Data is the file itself, attached to the model's input with MIMEType.
	Data []byte
	// Images are the pictures found in the document, already saved as session
	// assets, in document order.
	Images []DocumentImage
}

// DocumentImage is a picture from a document, stored as a session asset the
// agent can put on the canvas by its id.
type DocumentImage struct {
	AssetID       string
	MIMEType      string
	Label         string
	Width, Height int
	// Data, when set, is attached after the document so the model sees it.
	Data []byte
	// Seen: the model sees this picture (attached, or the document itself).
	Seen bool
}

func (d Document) promptData() *prompts.Document {
	pd := &prompts.Document{Name: d.Name, MIMEType: d.MIMEType, Note: d.Note, Text: d.Text, Truncated: d.Truncated}
	n := 0
	for _, img := range d.Images {
		line := prompts.DocumentImage{AssetID: img.AssetID, Label: img.Label, Seen: img.Seen}
		if img.Width > 0 {
			line.Size = fmt.Sprintf("%d×%d", img.Width, img.Height)
		}
		if len(img.Data) > 0 {
			n++
			line.Attachment = n
		}
		pd.Images = append(pd.Images, line)
	}
	return pd
}

// attachments are the document (when the model reads it natively) followed
// by its pictures, in the order promptData numbers them.
func (d Document) attachments() []Attachment {
	var out []Attachment
	if len(d.Data) > 0 {
		out = append(out, Attachment{MIMEType: d.MIMEType, Data: d.Data})
	}
	for _, img := range d.Images {
		if len(img.Data) > 0 {
			out = append(out, Attachment{MIMEType: img.MIMEType, Data: img.Data})
		}
	}
	return out
}

type queuedDocument struct {
	doc  Document
	done chan struct{}
}

// ReadDocument queues a document turn: one model call reads and summarises the
// document (stored on the session through Engine.FinishDocument), while an
// agent turn with the document in its input opens the discussion with 2–8
// slides. Document turns run on the loop's single-flight worker ahead of
// pending speech, without debounce. The returned channel closes when the
// turn has finished (or the loop has closed).
func (l *Loop) ReadDocument(doc Document) <-chan struct{} {
	done := make(chan struct{})
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		close(done)
		return done
	}
	l.docs = append(l.docs, queuedDocument{doc: doc, done: done})
	l.cond.Broadcast()
	// Large files take seconds to upload: start now, while the turn is queued
	// and the summary call starts, so neither waits for them in turn.
	if p, ok := l.model.(AttachmentPreparer); ok {
		go p.PrepareAttachments(l.ctx, doc.attachments())
	}
	return done
}

// executeDocumentTurn runs the summary call and the slide turn side by side,
// and returns once both are done.
func (l *Loop) executeDocumentTurn(doc Document, seenSeq int64, stats *TurnStats) int64 {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		l.summarizeDocument(doc)
	}()
	newSeen := l.executeTurnWith(seenSeq, stats, &doc)
	wg.Wait()
	return newSeen
}

// summarizeDocument asks the model for the document's summary and records it.
func (l *Loop) summarizeDocument(doc Document) {
	ctx, cancel := context.WithTimeout(l.ctx, l.cfg.TurnTimeout)
	defer cancel()
	log := l.cfg.Logger.With("session_id", l.engine.Session().ID, "document_id", doc.ID)
	started := time.Now()

	summary, err := l.documentSummary(ctx, doc)
	if l.ctx.Err() != nil {
		return // closing; the engine marks it failed on its next load
	}
	status, detail := canvas.DocumentReady, ""
	if err != nil {
		status, detail = canvas.DocumentFailed, err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			detail = "reading the document timed out"
		}
		log.Warn("document summary failed", "error", err)
	} else {
		log.Info("document summarized", "ms", time.Since(started).Milliseconds(), "chars", len(summary))
	}
	if _, err := l.engine.FinishDocument(l.ctx, doc.ID, status, summary, detail); err != nil {
		log.Warn("failed to record the document summary", "error", err)
	}
}

func (l *Loop) documentSummary(ctx context.Context, doc Document) (string, error) {
	msg, err := prompts.RenderDocumentSummary(*doc.promptData())
	if err != nil {
		return "", fmt.Errorf("render document summary prompt: %w", err)
	}
	resp, err := l.model.Generate(ctx, "", []Message{{Role: RoleUser, Text: msg, Attachments: doc.attachments()}}, nil)
	if err != nil {
		return "", err
	}
	summary := strings.TrimSpace(resp.Text)
	if summary == "" {
		return "", errors.New("the model returned no summary")
	}
	return summary, nil
}

// documentContextLine renders a document context entry for the turn prompt.
func documentContextLine(e canvas.ContextEntry) string {
	d := e.Document
	head := fmt.Sprintf("Document %q (%s), dropped on the canvas by a participant", d.Name, d.ID)
	if d.Note != "" {
		head += "; their note: " + d.Note
	}
	var line string
	switch d.Status {
	case canvas.DocumentReady:
		if t := strings.TrimSpace(e.Text); t != "" {
			line = head + ". Summary:\n" + t
		}
	case canvas.DocumentReading:
		line = head + " — being read now."
	}
	if line == "" || len(d.Images) == 0 {
		return line
	}
	ids := make([]string, len(d.Images))
	for i, img := range d.Images {
		ids[i] = img.AssetID
		if img.Label != "" {
			ids[i] += " (" + img.Label + ")"
		}
	}
	return line + "\nIts pictures, stored as assets you can show with show_image or hero_asset_id/images: " + strings.Join(ids, ", ")
}
