package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/genai"
)

// Attachments (a dropped PDF, its pictures) ride inline while they fit: a
// request carries at most ~20 MB inline, base64 included. What doesn't fit —
// the largest first — goes through the Gemini Files API: uploaded in
// parallel, once per process, and reused by hash until shortly before Gemini
// deletes it (48 h). An upload costs ~3 s whatever the size, so inline is
// preferred. Loop.ReadDocument starts the uploads as soon as a document is
// accepted (PrepareAttachments), so the turn finds them done or in flight.

const (
	// geminiInlineBudget is the raw bytes of attachments one request sends
	// inline (×4/3 as base64, leaving room for the prompt and history).
	geminiInlineBudget = 10 << 20
	geminiFileTTL      = 46 * time.Hour
	geminiFilePoll     = 500 * time.Millisecond
)

// AttachmentPreparer is a Model that can get attachments ready ahead of the
// call that sends them (Gemini uploads the large ones).
type AttachmentPreparer interface {
	PrepareAttachments(ctx context.Context, atts []Attachment)
}

var _ AttachmentPreparer = (*Gemini)(nil)

// toUpload picks which attachments go through the Files API: the largest,
// until the rest fit geminiInlineBudget. The choice depends only on the set,
// so PrepareAttachments and Generate agree.
func toUpload(atts []Attachment) []bool {
	upload := make([]bool, len(atts))
	total := 0
	for _, a := range atts {
		total += len(a.Data)
	}
	order := make([]int, len(atts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return len(atts[b].Data) - len(atts[a].Data) })
	for _, i := range order {
		if total <= geminiInlineBudget {
			break
		}
		upload[i] = true
		total -= len(atts[i].Data)
	}
	return upload
}

// PrepareAttachments starts uploading the attachments a request with them
// would upload, in parallel, and waits for them (errors are left for Generate
// to report).
func (g *Gemini) PrepareAttachments(ctx context.Context, atts []Attachment) {
	_, _ = g.uploadAll(ctx, atts)
}

// uploadAll uploads the attachments toUpload picks, in parallel, and returns
// their file URIs ("" for inline ones).
func (g *Gemini) uploadAll(ctx context.Context, atts []Attachment) ([]string, error) {
	upload := toUpload(atts)
	uris := make([]string, len(atts))
	errs := make([]error, len(atts))
	var wg sync.WaitGroup
	for i, a := range atts {
		if !upload[i] {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			uris[i], errs[i] = g.uploadedURI(ctx, a)
		}()
	}
	wg.Wait()
	return uris, errors.Join(errs...)
}

type geminiFile struct {
	done    chan struct{}
	uri     string
	err     error
	expires time.Time
}

type geminiFiles struct {
	mu    sync.Mutex
	files map[[32]byte]*geminiFile
}

// attachmentParts returns one part per attachment of a message: inline bytes,
// or a reference to the uploaded file.
func (g *Gemini) attachmentParts(ctx context.Context, atts []Attachment) ([]*genai.Part, error) {
	uris, err := g.uploadAll(ctx, atts)
	if err != nil {
		return nil, err
	}
	parts := make([]*genai.Part, len(atts))
	for i, a := range atts {
		if uris[i] != "" {
			parts[i] = genai.NewPartFromURI(uris[i], a.MIMEType)
		} else {
			parts[i] = genai.NewPartFromBytes(a.Data, a.MIMEType)
		}
	}
	return parts, nil
}

func (g *Gemini) uploadedURI(ctx context.Context, a Attachment) (string, error) {
	key := sha256.Sum256(append([]byte(a.MIMEType+"\x00"), a.Data...))
	g.files.mu.Lock()
	if g.files.files == nil {
		g.files.files = map[[32]byte]*geminiFile{}
	}
	f := g.files.files[key]
	if f != nil {
		select {
		case <-f.done:
			if f.err != nil || time.Now().After(f.expires) {
				f = nil // failed or about to expire: upload again
			}
		default: // another call is uploading it; wait for that one
		}
	}
	if f == nil {
		f = &geminiFile{done: make(chan struct{})}
		g.files.files[key] = f
		g.files.mu.Unlock()
		f.uri, f.err = g.upload(context.WithoutCancel(ctx), a)
		f.expires = time.Now().Add(geminiFileTTL)
		close(f.done)
	} else {
		g.files.mu.Unlock()
	}
	select {
	case <-f.done:
		return f.uri, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// upload sends the file and waits until Gemini has processed it.
func (g *Gemini) upload(ctx context.Context, a Attachment) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	start := time.Now()
	file, err := g.client.Files.Upload(ctx, bytes.NewReader(a.Data), &genai.UploadFileConfig{MIMEType: a.MIMEType})
	if err != nil {
		return "", fmt.Errorf("agent gemini upload %s (%d bytes): %w", a.MIMEType, len(a.Data), err)
	}
	for file.State == genai.FileStateProcessing {
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("agent gemini file %s still processing: %w", file.Name, ctx.Err())
		case <-time.After(geminiFilePoll):
		}
		if file, err = g.client.Files.Get(ctx, file.Name, nil); err != nil {
			return "", fmt.Errorf("agent gemini file state: %w", err)
		}
	}
	if file.State == genai.FileStateFailed {
		return "", fmt.Errorf("agent gemini could not process the %s file", a.MIMEType)
	}
	g.logger.Info("gemini file uploaded", "mime_type", a.MIMEType, "bytes", len(a.Data), "ms", time.Since(start).Milliseconds())
	return file.URI, nil
}
