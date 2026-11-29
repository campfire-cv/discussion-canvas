package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
)

// Pictures from documents dropped on the canvas are stored as session assets
// (origin "document") before the agent reads the document. The agent shows
// them as they are, never redrawn: as a slide of their own (show_image), as
// an infographic's hero (hero_asset_id) or on its items (images). Inside an
// infographic plan a document picture is an icon whose prompt is
// "asset:<asset_id>"; the job binds such icons to the stored picture instead
// of sending them to F13.

// assetPromptPrefix marks an infographic icon that shows a stored picture.
const assetPromptPrefix = "asset:"

// assetGetter reads asset metadata; store.Store satisfies it.
type assetGetter interface {
	GetAsset(ctx context.Context, sessionID, assetID string) (*canvas.Asset, error)
}

// ErrNotPicture is returned for an asset id that is not a stored raster picture of this session.
var ErrNotPicture = errors.New("not a picture asset of this session")

// sessionPicture returns a stored raster picture (a document image, an
// upload) of this session.
func (d Deps) sessionPicture(ctx context.Context, sessionID, assetID string) (*canvas.Asset, error) {
	g, ok := d.Assets.(assetGetter)
	if !ok {
		return nil, fmt.Errorf("mcp: asset store cannot read assets")
	}
	assetID = strings.TrimSpace(assetID)
	a, err := g.GetAsset(ctx, sessionID, assetID)
	if err != nil {
		return nil, fmt.Errorf("%w: %q (%v)", ErrNotPicture, assetID, err)
	}
	if a.Origin == canvas.AssetOriginAgent || a.ContentURL == "" || !strings.HasPrefix(a.ContentType, "image/") {
		return nil, fmt.Errorf("%w: %q", ErrNotPicture, assetID)
	}
	return a, nil
}

func pictureState(slotID string, a *canvas.Asset, alt string) htmlgen.ImageState {
	st := htmlgen.ImageState{
		ID: slotID, AssetID: a.ID, ContentURL: a.ContentURL, Alt: alt,
		Prompt: assetPromptPrefix + a.ID, Format: "color", Status: htmlgen.ImageStatusReady,
	}
	if a.Width != nil && a.Height != nil {
		st.Width, st.Height = int(*a.Width), int(*a.Height)
	}
	return st
}

// assetIDOfPrompt returns the asset id an icon prompt names, if it names one.
func assetIDOfPrompt(prompt string) (string, bool) {
	p := strings.TrimSpace(prompt)
	if !strings.HasPrefix(p, assetPromptPrefix) {
		return "", false
	}
	id := strings.TrimSpace(strings.TrimPrefix(p, assetPromptPrefix))
	return id, id != ""
}

// docImageArg is one entry of generate_infographic's `images`.
type docImageArg struct {
	AssetID string `json:"asset_id"`
	Caption string `json:"caption"`
}

// resolvePictures checks the requested pictures (and the hero's) belong to the
// session and returns them as ready icon states keyed by asset id, plus the
// planner's view of them.
func (d Deps) resolvePictures(ctx context.Context, sessionID string, args []docImageArg, heroAssetID string) (map[string]htmlgen.ImageState, []infographic.Picture, error) {
	if len(args) == 0 && heroAssetID == "" {
		return nil, nil, nil
	}
	states := map[string]htmlgen.ImageState{}
	var pics []infographic.Picture
	add := func(id, caption string, hero bool) error {
		a, err := d.sessionPicture(ctx, sessionID, id)
		if err != nil {
			return err
		}
		if _, dup := states[a.ID]; !dup {
			states[a.ID] = pictureState("", a, caption)
		}
		if !hero {
			pics = append(pics, infographic.Picture{Prompt: assetPromptPrefix + a.ID, Caption: caption})
		}
		return nil
	}
	if heroAssetID != "" {
		if err := add(heroAssetID, "", true); err != nil {
			return nil, nil, fmt.Errorf("hero_asset_id: %w", err)
		}
	}
	for _, im := range args {
		if err := add(im.AssetID, strings.TrimSpace(im.Caption), false); err != nil {
			return nil, nil, fmt.Errorf("images: %w", err)
		}
	}
	return states, pics, nil
}

func registerShowImageTool(r *Registry, d Deps, getEngine func(context.Context, string) (*canvas.Engine, error)) {
	r.Register(Tool{
		Name: "show_image",
		Description: "Put a stored picture on the canvas as a slide of its own, exactly as it is (no drawing, appears at once): " +
			"a chart, diagram or photo from a document a participant dropped. Use the asset_id the document's picture list gives.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "asset_id"],
			"properties": {
				"topic_id": {"type": "string"},
				"title": {"type": "string", "description": "Short slide title"},
				"asset_id": {"type": "string", "description": "The picture's asset id (a_…)"},
				"caption": {"type": "string", "description": "One short line on what to notice in the picture"}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID string `json:"topic_id"`
				Title   string `json:"title"`
				AssetID string `json:"asset_id"`
				Caption string `json:"caption"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if strings.TrimSpace(in.Title) == "" {
				return nil, fmt.Errorf("invalid arguments: title is required")
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}
			a, err := d.sessionPicture(ctx, sessionID, in.AssetID)
			if err != nil {
				return nil, err
			}
			payload := map[string]any{"asset_id": a.ID, "content_url": a.ContentURL, "alt": strings.TrimSpace(in.Caption)}
			if a.Width != nil && a.Height != nil {
				payload["width"], payload["height"] = int(*a.Width), int(*a.Height)
			}
			data, err := json.Marshal(payload)
			if err != nil {
				return nil, err
			}
			v, err := eng.CreateViz(ctx, in.TopicID, canvas.KindSVG, strings.TrimSpace(in.Title), strings.TrimSpace(in.Caption), data, nil, nil)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"viz_id": v.ID, "version": v.Version, "status": canvas.VizReady})
		},
	})
}
