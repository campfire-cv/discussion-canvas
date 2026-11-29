// Package blob stores image asset bytes. Callers use BlobStore only; drivers
// are `local` (disk), `r2` (Cloudflare R2 via S3-compatible API), and MemStore (tests).
package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ErrNotFound is returned by Get/Delete for unknown keys.
var ErrNotFound = errors.New("blob: not found")

// BlobStore is the storage contract from CLAUDE.md.
// Keys look like sessions/{session_id}/assets/{asset_id}.svg or .png.
type BlobStore interface {
	Put(ctx context.Context, key string, r io.Reader, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, string, error)
	Delete(ctx context.Context, key string) error
	URL(ctx context.Context, key string) (string, error)
}

// AssetKey builds the canonical key for a session SVG asset.
func AssetKey(sessionID, assetID string) string {
	return fmt.Sprintf("sessions/%s/assets/%s.svg", sessionID, assetID)
}

// PNGAssetKey builds the canonical key for a session PNG asset.
func PNGAssetKey(sessionID, assetID string) string {
	return fmt.Sprintf("sessions/%s/assets/%s.png", sessionID, assetID)
}

// ImageAssetKey builds the canonical key for a session raster asset; ext is
// ".png", ".jpg", ".gif" or ".webp".
func ImageAssetKey(sessionID, assetID, ext string) string {
	return fmt.Sprintf("sessions/%s/assets/%s%s", sessionID, assetID, ext)
}

// ContentTypeByExt maps an asset key's extension to its content type ("" if
// it is not an asset type).
func ContentTypeByExt(ext string) string {
	switch ext {
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return ""
}

// MemStore is an in-memory BlobStore for tests and offline dev.
type MemStore struct {
	// BaseURL prefixes URL(); empty means "mem://".
	BaseURL string

	mu    sync.RWMutex
	items map[string]memItem
}

type memItem struct {
	data        []byte
	contentType string
}

var _ BlobStore = (*MemStore)(nil)

func NewMemStore() *MemStore { return &MemStore{items: map[string]memItem{}} }

func (m *MemStore) Put(ctx context.Context, key string, r io.Reader, contentType string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("blob mem put %s: %w", key, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]memItem{}
	}
	m.items[key] = memItem{data: data, contentType: contentType}
	return nil
}

func (m *MemStore) Get(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	m.mu.RLock()
	it, ok := m.items[key]
	m.mu.RUnlock()
	if !ok {
		return nil, "", fmt.Errorf("blob mem get %s: %w", key, ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(it.data)), it.contentType, nil
}

func (m *MemStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[key]; !ok {
		return fmt.Errorf("blob mem delete %s: %w", key, ErrNotFound)
	}
	delete(m.items, key)
	return nil
}

func (m *MemStore) URL(_ context.Context, key string) (string, error) {
	base := m.BaseURL
	if base == "" {
		base = "mem://"
	}
	return base + key, nil
}

// Len reports how many objects are stored.
func (m *MemStore) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.items)
}
