package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

type storedSVG struct {
	id      string
	key     string
	asset   canvas.Asset
	data    json.RawMessage
	sources []canvas.Source
}

func (d Deps) storeSVG(ctx context.Context, sessionID, topicID, assetID, prompt string, result svggen.Result) (storedSVG, error) {
	sanitized, info, err := svgsafe.SanitizeWithLimit(result.SVG, d.MaxAssetBytes)
	if err != nil {
		return storedSVG{}, fmt.Errorf("mcp: sanitize svg: %w", err)
	}
	if err := svggen.CheckSafe(sanitized); err != nil {
		return storedSVG{}, fmt.Errorf("mcp: unsafe svg: %w", err)
	}
	id := strings.TrimSpace(assetID)
	if id == "" {
		id = ids.NewAsset()
	}
	key := blob.AssetKey(sessionID, id)
	contentURL, err := d.Blobs.URL(ctx, key)
	if err != nil {
		return storedSVG{}, fmt.Errorf("mcp: svg asset url: %w", err)
	}
	w, h := info.Width, info.Height
	if w <= 0 {
		w = result.Width
	}
	if h <= 0 {
		h = result.Height
	}
	if result.Prompt != "" {
		prompt = result.Prompt
	}
	now := time.Now().UTC()
	asset := &canvas.Asset{
		ID: id, SessionID: sessionID, TopicID: &topicID, Origin: canvas.AssetOriginAgent,
		Name: result.Name, ContentType: "image/svg+xml", SizeBytes: int64(len(sanitized)), SHA256: info.SHA256,
		BlobKey: key, ContentURL: contentURL, GenerationPrompt: prompt, CreatedAt: now, UpdatedAt: now,
	}
	payload := map[string]any{"asset_id": id, "content_url": contentURL, "alt": result.Alt}
	if result.Comparison != nil {
		payload["comparison"] = result.Comparison // read back by the next edit (storedComparison)
	}
	if w > 0 {
		wf := float64(w)
		asset.Width = &wf
		payload["width"] = w
	}
	if h > 0 {
		hf := float64(h)
		asset.Height = &hf
		payload["height"] = h
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return storedSVG{}, fmt.Errorf("mcp: encode svg visualization: %w", err)
	}
	if err := d.Blobs.Put(ctx, key, bytes.NewReader(sanitized), "image/svg+xml"); err != nil {
		return storedSVG{}, fmt.Errorf("mcp: store svg blob: %w", err)
	}
	if err := d.Assets.PutAsset(ctx, asset); err != nil {
		return storedSVG{}, fmt.Errorf("mcp: persist asset: %w", err)
	}
	sources := make([]canvas.Source, 0, len(result.Sources))
	for _, url := range result.Sources {
		if url != "" {
			sources = append(sources, canvas.Source{URL: url})
		}
	}
	return storedSVG{id: id, key: key, asset: *asset, data: data, sources: sources}, nil
}

// storedComparison is the comparison plan saved in an svg visualization's data, if any.
func storedComparison(data json.RawMessage) *svggen.Comparison {
	var stored struct {
		Comparison *svggen.Comparison `json:"comparison"`
	}
	if len(data) == 0 || json.Unmarshal(data, &stored) != nil || stored.Comparison == nil || stored.Comparison.Validate() != nil {
		return nil
	}
	return stored.Comparison
}

// svgGenerationTimeout bounds one background drawing (generation + picture revision).
const svgGenerationTimeout = 3 * time.Minute

// svgJob is one generate_svg call: what to draw and for which session engine.
type svgJob struct {
	eng    *canvas.Engine
	req    svggen.Request
	prompt string // generation prompt recorded on the asset
}

// generate draws and stores the SVG. Provider rejections become ToolErrors the agent can act on.
func (d Deps) generate(ctx context.Context, job svgJob, assetID string) (storedSVG, svggen.Result, error) {
	res, err := d.SVGGenerator.Generate(ctx, job.req)
	if err != nil {
		var providerErr *svggen.ProviderError
		if errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnprocessableEntity && providerErr.Code == "unsupported_request" {
			return storedSVG{}, res, &ToolError{
				Code:    providerErr.Code,
				Message: "Retry generate_svg once with a simpler prompt. Keep the requested subjects, essential data, and steps, and omit optional design details.",
				cause:   err,
			}
		}
		return storedSVG{}, res, err
	}
	saved, err := d.storeSVG(ctx, job.req.SessionID, job.req.TopicID, assetID, job.prompt, res)
	return saved, res, err
}

// generateSVGNow is the blocking generate_svg path (no BackgroundContext).
func (d Deps) generateSVGNow(ctx context.Context, job svgJob, vizID string) (json.RawMessage, error) {
	saved, _, err := d.generate(ctx, job, "")
	if err != nil {
		return nil, err
	}
	var v canvas.Viz
	if vizID == "" {
		v, err = job.eng.CreateViz(ctx, job.req.TopicID, canvas.KindSVG, job.req.Title, "", saved.data, nil, saved.sources)
	} else {
		v, err = job.eng.ReplaceViz(ctx, vizID, canvas.KindSVG, job.req.Title, "", saved.data, nil, saved.sources)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"asset_id": saved.id, "viz_id": v.ID, "version": v.Version, "status": canvas.VizReady})
}

// runSVGJob draws a pending viz in the background and publishes the result on the canvas:
// viz.replaced (status ready) on success, viz.updated (status failed) on error. If the viz
// was edited or removed meanwhile, the result is discarded.
func (d Deps) runSVGJob(job svgJob, pending canvas.Viz) {
	ctx, cancel := context.WithTimeout(d.BackgroundContext, svgGenerationTimeout)
	defer cancel()
	log := slog.With("session_id", pending.SessionID, "viz_id", pending.ID)

	saved, res, err := d.generate(ctx, job, pending.PendingAssetID)
	if err != nil {
		log.Warn("background SVG generation failed", "error", err)
		if _, ferr := job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err)); ferr != nil &&
			!errors.Is(ferr, canvas.ErrVizVersionChanged) && !errors.Is(ferr, canvas.ErrVizNotFound) {
			log.Warn("could not record SVG generation failure", "error", ferr)
		}
		return
	}
	v, err := job.eng.ReplaceVizIfVersion(ctx, pending.ID, pending.Version, canvas.KindSVG, job.req.Title, "", saved.data, nil, saved.sources)
	if err != nil {
		if !errors.Is(err, canvas.ErrVizVersionChanged) && !errors.Is(err, canvas.ErrVizNotFound) {
			log.Warn("could not publish generated SVG", "error", err)
		}
		d.discardSVG(ctx, pending.SessionID, saved)
		return
	}
	if aerr := job.eng.EmitAssetCreated(ctx, saved.asset); aerr != nil {
		log.Warn("could not emit asset.created for SVG", "asset_id", saved.id, "error", aerr)
	}
	if res.Upgrade != nil {
		d.publishSVGUpgrade(ctx, job.eng, v, res.Upgrade)
	}
}

// failureDetail is the short reason shown to the agent and clients for a failed job.
func failureDetail(err error) string {
	var toolErr *ToolError
	if errors.As(err, &toolErr) {
		return toolErr.Code + ": " + toolErr.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "generation timed out"
	}
	return truncateRunes(err.Error(), 300)
}

// pendingVizByTitle finds a viz of the topic already being generated under the same
// title, so a repeated generate_svg call doesn't start a duplicate job.
func pendingVizByTitle(eng *canvas.Engine, topicID, title string) (canvas.Viz, bool) {
	for _, v := range eng.Snapshot().Visualizations {
		if v.Pending() && v.TopicID == topicID && strings.EqualFold(strings.TrimSpace(v.Title), strings.TrimSpace(title)) {
			return v, true
		}
	}
	return canvas.Viz{}, false
}

func generatingResult(v canvas.Viz, already bool) (json.RawMessage, error) {
	note := "Drawing in the background; the canvas shows it when it is ready and the canvas state lists its status. Do not call generate_svg for it again while it is generating."
	if already {
		note = "This visualization is already being generated. Do not call generate_svg for it again; it appears on the canvas when ready."
	}
	out := map[string]any{"viz_id": v.ID, "version": v.Version, "status": canvas.VizGenerating, "note": note}
	if v.PendingAssetID != "" {
		out["asset_id"] = v.PendingAssetID
	}
	return json.Marshal(out)
}

func (d Deps) discardSVG(ctx context.Context, sessionID string, saved storedSVG) {
	if remover, ok := d.Assets.(interface {
		DeleteAsset(context.Context, string, string) error
	}); ok {
		if err := remover.DeleteAsset(ctx, sessionID, saved.id); err == nil {
			_ = d.Blobs.Delete(ctx, saved.key)
		}
	}
}

func (d Deps) publishSVGUpgrade(ctx context.Context, eng *canvas.Engine, preview canvas.Viz, upgrade func(context.Context) (svggen.Result, error)) {
	result, err := upgrade(ctx)
	if err != nil {
		slog.Warn("SVG picture revision unavailable", "viz_id", preview.ID, "error", err)
		return
	}
	current, err := eng.GetVizVersion(ctx, preview.ID, 0)
	if err != nil || current.Removed || current.Version != preview.Version {
		return
	}
	saved, err := d.storeSVG(ctx, preview.SessionID, preview.TopicID, "", "", result)
	if err != nil {
		slog.Warn("could not save SVG picture revision", "viz_id", preview.ID, "error", err)
		return
	}
	_, err = eng.ReplaceVizIfVersion(ctx, preview.ID, preview.Version, preview.Kind, preview.Title, preview.Subtitle, saved.data, preview.Options, saved.sources)
	if errors.Is(err, canvas.ErrVizVersionChanged) || errors.Is(err, canvas.ErrVizNotFound) {
		// A manual edit or removal won the race. The unpublished picture asset can be discarded.
		d.discardSVG(ctx, preview.SessionID, saved)
	} else if err != nil {
		slog.Warn("could not publish SVG picture revision", "viz_id", preview.ID, "error", err)
	}
}
