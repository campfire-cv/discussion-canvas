package canvas

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrDocumentNotFound is returned for a document id this session doesn't have.
var ErrDocumentNotFound = errors.New("document not found")

// documentInterruptedDetail marks a document whose reading died with the previous server process.
const documentInterruptedDetail = "reading was interrupted (server restarted); drop the file again"

// AddDocument records a dropped document on the session as a context entry
// with status reading, persists it and emits document.updated. ref.ID must be
// set; Status is forced to reading.
func (e *Engine) AddDocument(ctx context.Context, ref DocumentRef) (Document, error) {
	if strings.TrimSpace(ref.ID) == "" {
		return Document{}, fmt.Errorf("document id is required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now().UTC().Truncate(time.Millisecond)
	ref.Status, ref.StatusDetail = DocumentReading, ""
	d := ref
	entry := ContextEntry{AddedAt: now, Document: &d}
	e.session.Context = append(e.session.Context, entry)
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		e.session.Context = e.session.Context[:len(e.session.Context)-1]
		return Document{}, fmt.Errorf("add document: %w", err)
	}
	doc, _ := entry.AsDocument()
	if err := e.emitLocked(ctx, EventDocument, DocumentPayload{Document: doc}); err != nil {
		return Document{}, err
	}
	return doc, nil
}

// FinishDocument records the outcome of reading a document: status ready with
// the agent's summary (kept as the entry's text, so later turns see it in the
// session context), or failed with a reason. It emits document.updated.
func (e *Engine) FinishDocument(ctx context.Context, docID, status, summary, detail string) (Document, error) {
	if status != DocumentReady && status != DocumentFailed {
		return Document{}, fmt.Errorf("invalid document status %q", status)
	}
	e.mu.Lock()
	defer e.mu.Unlock()

	idx := -1
	for i, c := range e.session.Context {
		if c.Document != nil && c.Document.ID == docID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Document{}, fmt.Errorf("%w: %q", ErrDocumentNotFound, docID)
	}
	prev := e.session.Context[idx]
	entry := prev
	d := *prev.Document // copy on write: Session() hands out shallow copies
	d.Status, d.StatusDetail = status, detail
	entry.Document = &d
	if status == DocumentReady {
		entry.Text = strings.TrimSpace(summary)
	}
	now := e.now().UTC().Truncate(time.Millisecond)
	prevUpdated := e.session.UpdatedAt
	e.session.Context[idx] = entry
	e.session.UpdatedAt = now
	if err := e.store.UpdateSession(ctx, &e.session); err != nil {
		e.session.Context[idx], e.session.UpdatedAt = prev, prevUpdated
		return Document{}, fmt.Errorf("finish document: %w", err)
	}
	doc, _ := entry.AsDocument()
	if err := e.emitLocked(ctx, EventDocument, DocumentPayload{Document: doc}); err != nil {
		return Document{}, err
	}
	return doc, nil
}

// Documents returns the session's documents in the order they were added.
func (e *Engine) Documents() []Document {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Document
	for _, c := range e.session.Context {
		if d, ok := c.AsDocument(); ok {
			out = append(out, d)
		}
	}
	return out
}

// failInterruptedDocuments marks documents left reading by a dead process as
// failed (in memory; persisted with the next session update).
func failInterruptedDocuments(s *Session) {
	for i, c := range s.Context {
		if c.Document != nil && c.Document.Status == DocumentReading {
			d := *c.Document
			d.Status, d.StatusDetail = DocumentFailed, documentInterruptedDetail
			s.Context[i].Document = &d
		}
	}
}
