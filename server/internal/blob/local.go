package blob

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// New selects the configured asset storage driver.
func New(cfg config.Config) (BlobStore, error) {
	switch cfg.StorageDriver {
	case "local":
		return &Local{Dir: cfg.AssetsDir}, nil
	case "mem":
		return NewMemStore(), nil
	case "r2":
		return NewR2(R2Config{
			AccountID:       cfg.R2AccountID,
			AccessKeyID:     cfg.R2AccessKeyID,
			SecretAccessKey: cfg.R2SecretAccessKey,
			Bucket:          cfg.R2Bucket,
			PublicBaseURL:   cfg.R2PublicBaseURL,
		})
	default:
		return nil, fmt.Errorf("blob: unsupported storage driver %q", cfg.StorageDriver)
	}
}

// Local stores SVG bytes under Dir using the canonical session asset key.
type Local struct {
	Dir string
}

func (l *Local) Put(ctx context.Context, key string, r io.Reader, _ string) error {
	if _, err := assetContentURL(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(l.Dir, 0o750); err != nil {
		return fmt.Errorf("blob create asset root: %w", err)
	}
	root, err := os.OpenRoot(l.Dir)
	if err != nil {
		return fmt.Errorf("blob open asset root: %w", err)
	}
	defer root.Close()
	dir := path.Dir(key)
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("blob create asset dir: %w", err)
	}
	tmp := path.Join(dir, "."+rand.Text())
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return fmt.Errorf("blob open temporary asset: %w", err)
	}
	defer root.Remove(tmp)
	_, writeErr := io.Copy(file, r)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("blob write temporary asset: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Rename(tmp, key); err != nil {
		return fmt.Errorf("blob save asset: %w", err)
	}
	return nil
}

func (l *Local) Get(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if _, err := assetContentURL(key); err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(l.Dir)
	if err != nil {
		return nil, "", localAssetError(err)
	}
	defer root.Close()
	file, err := root.Open(key)
	if err != nil {
		return nil, "", localAssetError(err)
	}
	if ct := ContentTypeByExt(path.Ext(key)); ct != "" {
		return file, ct, nil
	}
	return file, "image/svg+xml", nil
}

func (l *Local) Delete(ctx context.Context, key string) error {
	if _, err := assetContentURL(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(l.Dir)
	if err != nil {
		return localAssetError(err)
	}
	defer root.Close()
	if err := root.Remove(key); err != nil {
		return localAssetError(err)
	}
	return nil
}

func (l *Local) URL(_ context.Context, key string) (string, error) {
	return assetContentURL(key)
}

func assetContentURL(key string) (string, error) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] != "sessions" || parts[2] != "assets" {
		return "", fmt.Errorf("blob: invalid asset key %q", key)
	}
	ext := path.Ext(parts[3])
	assetID := strings.TrimSuffix(parts[3], ext)
	if ContentTypeByExt(ext) == "" || !ids.ValidSession(parts[1]) || !ids.ValidAsset(assetID) {
		return "", fmt.Errorf("blob: invalid asset key %q", key)
	}
	return "/api/sessions/" + parts[1] + "/assets/" + assetID + "/content", nil
}

func localAssetError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return fmt.Errorf("blob access local asset: %w", err)
}
