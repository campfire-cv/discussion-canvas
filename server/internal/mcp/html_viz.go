package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlsafe"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

// htmlGenerationTimeout bounds one HTML page job (layout planning + parallel F13 drawings).
const htmlGenerationTimeout = 4 * time.Minute

type htmlJob struct {
	eng *canvas.Engine
	req htmlgen.Request
}

func (d Deps) imageGenerator() svggen.Generator {
	if d.ImageGenerator != nil {
		return d.ImageGenerator
	}
	return d.SVGGenerator
}

// storedHTMLData decodes HtmlData from an existing html visualization, if present.
func storedHTMLData(data json.RawMessage) *htmlgen.Data {
	if len(data) == 0 {
		return nil
	}
	var out htmlgen.Data
	if err := json.Unmarshal(data, &out); err != nil || strings.TrimSpace(out.HTML) == "" {
		return nil
	}
	return &out
}

func htmlReuseKey(format, prompt string) string {
	return format + "\x00" + strings.TrimSpace(prompt)
}

// runHTMLJob runs the progressive HTML visualization pipeline:
//  1. Plan the semantic <div> + F13 image list via HTMLPlanner.
//  2. Pre-allocate asset IDs & content URLs (reusing ready assets on edits), sanitize & bind <div>.
//  3. Publish the <div> structure immediately (viz.updated) so the frontend renders the layout.
//  4. Generate all pending F13 images in parallel; as each finishes, store its asset, emit
//     asset.created, and publish viz.updated with that image marked ready (or failed).
func (d Deps) runHTMLJob(ctx context.Context, job htmlJob, pending canvas.Viz) (canvas.Viz, error) {
	log := slog.With("session_id", pending.SessionID, "viz_id", pending.ID)

	plan, err := d.HTMLPlanner.Plan(ctx, job.req)
	if err != nil {
		log.Warn("HTML page planning failed", "error", err)
		if _, ferr := job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err)); ferr != nil &&
			!errors.Is(ferr, canvas.ErrVizVersionChanged) && !errors.Is(ferr, canvas.ErrVizNotFound) {
			log.Warn("could not record HTML planning failure", "error", ferr)
		}
		return canvas.Viz{}, err
	}

	// Build reuse map from previous ready images so edits don't redraw unchanged elements.
	reuse := map[string]htmlgen.ImageState{}
	if job.req.Previous != nil {
		for _, prev := range job.req.Previous.Images {
			if prev.Status == htmlgen.ImageStatusReady && prev.AssetID != "" && prev.ContentURL != "" {
				reuse[htmlReuseKey(prev.Format, prev.Prompt)] = prev
			}
		}
	}

	allStates := make(map[string]htmlgen.ImageState, len(plan.Images))
	bindings := make([]htmlsafe.ImageBinding, 0, len(plan.Images))
	for _, spec := range plan.Images {
		var st htmlgen.ImageState
		if prev, ok := reuse[htmlReuseKey(spec.Format, spec.Prompt)]; ok {
			st = htmlgen.ImageState{
				ID:         spec.ID,
				AssetID:    prev.AssetID,
				ContentURL: prev.ContentURL,
				Alt:        spec.Alt,
				Prompt:     spec.Prompt,
				Format:     spec.Format,
				Status:     htmlgen.ImageStatusReady,
				Width:      prev.Width,
				Height:     prev.Height,
			}
		} else {
			assetID := ids.NewAsset()
			key := blob.AssetKey(job.req.SessionID, assetID)
			contentURL, err := d.Blobs.URL(ctx, key)
			if err != nil {
				log.Warn("HTML image URL allocation failed", "image_id", spec.ID, "error", err)
				_, _ = job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err))
				return canvas.Viz{}, err
			}
			st = htmlgen.ImageState{
				ID:         spec.ID,
				AssetID:    assetID,
				ContentURL: contentURL,
				Alt:        spec.Alt,
				Prompt:     spec.Prompt,
				Format:     spec.Format,
				Status:     htmlgen.ImageStatusGenerating,
			}
		}
		allStates[spec.ID] = st
		bindings = append(bindings, htmlsafe.ImageBinding{
			ID:         st.ID,
			AssetID:    st.AssetID,
			ContentURL: st.ContentURL,
			Alt:        st.Alt,
			Status:     st.Status,
			Width:      st.Width,
			Height:     st.Height,
		})
	}

	sanitizedHTML, boundIDs, err := htmlsafe.SanitizeAndBind(plan.HTML, bindings)
	if err != nil {
		log.Warn("HTML sanitization failed", "error", err)
		_, _ = job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err))
		return canvas.Viz{}, err
	}

	// Keep only images actually referenced in the sanitized <div>.
	images := make([]htmlgen.ImageState, 0, len(boundIDs))
	pendingIdx := make([]int, 0, len(boundIDs))
	for _, id := range boundIDs {
		st := allStates[id]
		if st.Status == htmlgen.ImageStatusGenerating {
			pendingIdx = append(pendingIdx, len(images))
		}
		images = append(images, st)
	}

	sources := make([]canvas.Source, 0, len(job.req.Findings))
	seenURL := map[string]bool{}
	for _, f := range job.req.Findings {
		if f.URL != "" && !seenURL[f.URL] {
			seenURL[f.URL] = true
			sources = append(sources, canvas.Source{URL: f.URL, Title: f.Title})
		}
	}

	initialStatus := canvas.VizReady
	if len(pendingIdx) > 0 {
		initialStatus = canvas.VizGenerating
	}

	initialData, err := json.Marshal(htmlgen.Data{
		HTML:   sanitizedHTML,
		Layout: plan.Layout,
		Images: images,
	})
	if err != nil {
		_, _ = job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err))
		return canvas.Viz{}, err
	}

	current, err := job.eng.UpdateHTMLVizIfVersion(ctx, pending.ID, pending.Version, job.req.Title, job.req.Subtitle, initialData, sources, initialStatus)
	if err != nil {
		if !errors.Is(err, canvas.ErrVizVersionChanged) && !errors.Is(err, canvas.ErrVizNotFound) {
			log.Warn("could not publish HTML page structure", "error", err)
		}
		return canvas.Viz{}, err
	}

	if len(pendingIdx) == 0 {
		return current, nil
	}

	// Generate each pending F13 image in parallel and publish incremental updates as each finishes.
	imgGen := d.imageGenerator()
	genCtx, cancelGen := context.WithCancel(ctx)
	defer cancelGen()

	var (
		stateMu   sync.Mutex
		curViz    = current
		curHTML   = sanitizedHTML
		remaining = len(pendingIdx)
	)

	var wg sync.WaitGroup
	for _, idx := range pendingIdx {
		wg.Go(func() {
			if genCtx.Err() != nil {
				return
			}
			spec := images[idx]
			f13Req := svggen.Request{
				SessionID: job.req.SessionID,
				TopicID:   job.req.TopicID,
				Title:     spec.Alt,
				Prompt:    htmlgen.F13Prompt(spec.Prompt, spec.Format),
				Style:     svggen.StyleCard,
			}
			res, genErr := imgGen.Generate(genCtx, f13Req)
			var (
				asset *canvas.Asset
				w, h  int
			)
			if genErr == nil {
				asset, w, h, genErr = d.storePreallocatedSVG(genCtx, job.req.SessionID, job.req.TopicID, spec.AssetID, spec.ContentURL, f13Req.Prompt, res)
			}

			stateMu.Lock()
			defer stateMu.Unlock()

			if genErr != nil {
				log.Warn("HTML F13 image generation failed", "image_id", spec.ID, "asset_id", spec.AssetID, "error", genErr)
				images[idx].Status = htmlgen.ImageStatusFailed
				images[idx].Error = failureDetail(genErr)
				if updatedHTML, uerr := htmlsafe.UpdateImageStatus(curHTML, spec.ID, htmlgen.ImageStatusFailed, 0, 0); uerr == nil {
					curHTML = updatedHTML
				}
			} else {
				images[idx].Status = htmlgen.ImageStatusReady
				images[idx].Width = w
				images[idx].Height = h
				if updatedHTML, uerr := htmlsafe.UpdateImageStatus(curHTML, spec.ID, htmlgen.ImageStatusReady, w, h); uerr == nil {
					curHTML = updatedHTML
				}
				if asset != nil {
					if aerr := job.eng.EmitAssetCreated(context.WithoutCancel(ctx), *asset); aerr != nil {
						log.Warn("could not emit asset.created", "asset_id", asset.ID, "error", aerr)
					}
				}
			}

			remaining--
			nextStatus := canvas.VizGenerating
			if remaining == 0 {
				nextStatus = canvas.VizReady
			}
			dataBytes, merr := json.Marshal(htmlgen.Data{
				HTML:   curHTML,
				Layout: plan.Layout,
				Images: images,
			})
			if merr != nil {
				log.Warn("could not marshal updated HTML data", "error", merr)
				return
			}
			nextViz, uerr := job.eng.UpdateHTMLVizIfVersion(context.WithoutCancel(ctx), curViz.ID, curViz.Version, "", "", dataBytes, nil, nextStatus)
			if uerr != nil {
				if errors.Is(uerr, canvas.ErrVizVersionChanged) || errors.Is(uerr, canvas.ErrVizNotFound) {
					cancelGen()
				} else {
					log.Warn("could not publish HTML image progress", "image_id", spec.ID, "error", uerr)
				}
				return
			}
			curViz = nextViz
		})
	}
	wg.Wait()

	stateMu.Lock()
	finalViz := curViz
	stateMu.Unlock()
	return finalViz, nil
}

// storePreallocatedSVG sanitizes and stores an F13 SVG under a pre-allocated assetID.
func (d Deps) storePreallocatedSVG(ctx context.Context, sessionID, topicID, assetID, contentURL, prompt string, result svggen.Result) (*canvas.Asset, int, int, error) {
	sanitized, info, err := svgsafe.SanitizeWithLimit(result.SVG, d.MaxAssetBytes)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("mcp: sanitize svg: %w", err)
	}
	if err := svggen.CheckSafe(sanitized); err != nil {
		return nil, 0, 0, fmt.Errorf("mcp: unsafe svg: %w", err)
	}
	key := blob.AssetKey(sessionID, assetID)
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
		ID:               assetID,
		SessionID:        sessionID,
		TopicID:          &topicID,
		Origin:           canvas.AssetOriginAgent,
		Name:             result.Name,
		ContentType:      "image/svg+xml",
		SizeBytes:        int64(len(sanitized)),
		SHA256:           info.SHA256,
		BlobKey:          key,
		ContentURL:       contentURL,
		GenerationPrompt: prompt,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if w > 0 {
		wf := float64(w)
		asset.Width = &wf
	}
	if h > 0 {
		hf := float64(h)
		asset.Height = &hf
	}
	// A generation job outlives the request that started it, so the session may
	// have been deleted while the image was being drawn. Publishing then would
	// resurrect an asset of a deleted session; check before and after writing.
	if err := d.requireSession(ctx, sessionID); err != nil {
		return nil, 0, 0, err
	}
	if err := d.Blobs.Put(ctx, key, bytes.NewReader(sanitized), "image/svg+xml"); err != nil {
		return nil, 0, 0, fmt.Errorf("mcp: store svg blob: %w", err)
	}
	if err := d.Assets.PutAsset(ctx, asset); err != nil {
		d.discardBlob(key)
		return nil, 0, 0, fmt.Errorf("mcp: persist asset: %w", err)
	}
	// Deletion may have scanned the session's assets between the first check
	// and the writes above; if the session is gone now, withdraw the bytes.
	if err := d.requireSession(ctx, sessionID); err != nil {
		d.discardBlob(key)
		return nil, 0, 0, err
	}
	return asset, w, h, nil
}

// requireSession fails when the session no longer exists (or cannot be
// confirmed), so that background jobs do not publish into a deleted session.
func (d Deps) requireSession(ctx context.Context, sessionID string) error {
	if d.Engines == nil {
		return nil
	}
	if _, err := d.Engines.Get(ctx, sessionID); err != nil {
		return fmt.Errorf("mcp: session %s is not available: %w", sessionID, err)
	}
	return nil
}

// discardBlob removes bytes written for an asset that must not be published.
func (d Deps) discardBlob(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Blobs.Delete(ctx, key); err != nil && !errors.Is(err, blob.ErrNotFound) {
		slog.Warn("could not remove unpublished asset bytes", "key", key, "error", err)
	}
}
