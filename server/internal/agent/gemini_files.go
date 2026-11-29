package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"google.golang.org/genai"
)

// Large attachments (a dropped PDF, its pictures) go through the Gemini Files
// API instead of inline: a request carries at most ~20 MB inline, base64
// included, and every step of a turn resends the turn's first message. Each
// file is uploaded once per process and reused by hash until shortly before
// Gemini deletes it (48 h).

const (
	// geminiInlineMaxBytes: attachments up to this size are sent inline.
	geminiInlineMaxBytes = 1 << 20
	geminiFileTTL        = 46 * time.Hour
	geminiFilePoll       = 500 * time.Millisecond
)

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

// attachmentPart returns the part for an attachment: inline bytes when small,
// else a reference to the uploaded file.
func (g *Gemini) attachmentPart(ctx context.Context, a Attachment) (*genai.Part, error) {
	if len(a.Data) <= geminiInlineMaxBytes {
		return genai.NewPartFromBytes(a.Data, a.MIMEType), nil
	}
	uri, err := g.uploadedURI(ctx, a)
	if err != nil {
		return nil, err
	}
	return genai.NewPartFromURI(uri, a.MIMEType), nil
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
