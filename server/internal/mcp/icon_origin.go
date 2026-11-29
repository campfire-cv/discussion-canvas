package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
)

// checkInfographicIcons rejects raw infographic data whose icon slots point anywhere but at
// an asset of this session. Icon content URLs end up in the browser as image requests, so a
// caller-supplied URL must not be trusted: each slot's content_url has to be the URL the
// server itself derives for that asset id (a pre-allocated slot), or the URL recorded on a
// stored asset of this session.
func (d Deps) checkInfographicIcons(ctx context.Context, sessionID, kind string, data json.RawMessage) error {
	if kind != canvas.KindInfographic || len(data) == 0 {
		return nil
	}
	var spec infographic.Data
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil // the engine's validation reports malformed data
	}
	for _, icon := range spec.Icons {
		if err := d.checkIconOrigin(ctx, sessionID, icon.AssetID, icon.ContentURL); err != nil {
			return fmt.Errorf("infographic icon %q: %w", icon.ID, err)
		}
	}
	return nil
}

func (d Deps) checkIconOrigin(ctx context.Context, sessionID, assetID, contentURL string) error {
	if !ids.ValidAsset(assetID) || strings.TrimSpace(contentURL) == "" {
		return fmt.Errorf("asset_id and content_url must reference an asset of this session; use generate_infographic for illustrations (raw infographic data takes icons: [])")
	}
	if d.Blobs != nil {
		for _, key := range []string{blob.AssetKey(sessionID, assetID), blob.PNGAssetKey(sessionID, assetID)} {
			if u, err := d.Blobs.URL(ctx, key); err == nil && u == contentURL {
				return nil
			}
		}
	}
	if g, ok := d.Assets.(assetGetter); ok {
		if a, err := g.GetAsset(ctx, sessionID, assetID); err == nil && a.ContentURL != "" && a.ContentURL == contentURL {
			return nil
		}
	}
	return fmt.Errorf("content_url does not belong to asset %q of this session", assetID)
}
