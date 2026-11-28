package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

// infographicGenerationTimeout bounds one infographic job (layout planning + parallel F13 icons).
const infographicGenerationTimeout = 4 * time.Minute

type infographicJob struct {
	eng *canvas.Engine
	req infographic.Request
}

// storedInfographicData decodes infographic.Data from an existing infographic visualization, if present.
func storedInfographicData(data json.RawMessage) *infographic.Data {
	if len(data) == 0 {
		return nil
	}
	var out infographic.Data
	if err := json.Unmarshal(data, &out); err != nil || len(out.Items) == 0 {
		return nil
	}
	return &out
}

// runInfographicJob runs the progressive D3 infographic pipeline:
//  1. Plan the layout and F13 icon specs via InfographicPlanner.
//  2. Validate the layout and pre-allocate asset IDs & content URLs (reusing ready assets on edits).
//  3. Publish the layout immediately (viz.updated) so the browser renders the layout.
//  4. Generate and publish the lead illustration, then generate any remaining illustrations
//     in parallel. Publish each completed slot as its own visualization revision.
func (d Deps) runInfographicJob(ctx context.Context, job infographicJob, pending canvas.Viz) (canvas.Viz, error) {
	log := slog.With("session_id", pending.SessionID, "viz_id", pending.ID)

	plan, err := d.InfographicPlanner.Plan(ctx, job.req)
	if err != nil {
		log.Warn("infographic planning failed", "error", err)
		if _, ferr := job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err)); ferr != nil &&
			!errors.Is(ferr, canvas.ErrVizVersionChanged) && !errors.Is(ferr, canvas.ErrVizNotFound) {
			log.Warn("could not record infographic planning failure", "error", ferr)
		}
		return canvas.Viz{}, err
	}

	if err := plan.Validate(); err != nil {
		log.Warn("infographic validation failed", "error", err)
		if _, ferr := job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err)); ferr != nil &&
			!errors.Is(ferr, canvas.ErrVizVersionChanged) && !errors.Is(ferr, canvas.ErrVizNotFound) {
			log.Warn("could not record infographic validation failure", "error", ferr)
		}
		return canvas.Viz{}, err
	}

	// Build reuse map from previous ready icons so edits don't redraw unchanged slots.
	reuse := map[string]htmlgen.ImageState{}
	if job.req.Previous != nil {
		for _, prev := range job.req.Previous.Icons {
			if prev.Status == htmlgen.ImageStatusReady && prev.AssetID != "" && prev.ContentURL != "" {
				reuse[htmlReuseKey(prev.Format, prev.Prompt)] = prev
			}
		}
	}

	icons := make([]htmlgen.ImageState, 0, len(plan.Icons))
	pendingIdx := make([]int, 0, len(plan.Icons))
	for _, spec := range plan.Icons {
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
				log.Warn("infographic icon URL allocation failed", "icon_id", spec.ID, "error", err)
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
			pendingIdx = append(pendingIdx, len(icons))
		}
		icons = append(icons, st)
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

	initialData, err := json.Marshal(infographic.Data{
		Spec:  plan.Spec,
		Icons: icons,
	})
	if err != nil {
		_, _ = job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err))
		return canvas.Viz{}, err
	}

	current, err := job.eng.UpdateProgressiveVizIfVersion(ctx, canvas.KindInfographic, pending.ID, pending.Version, job.req.Title, "", initialData, sources, initialStatus)
	if err != nil {
		if !errors.Is(err, canvas.ErrVizVersionChanged) && !errors.Is(err, canvas.ErrVizNotFound) {
			log.Warn("could not publish infographic structure", "error", err)
		}
		return canvas.Viz{}, err
	}

	if len(pendingIdx) == 0 {
		return current, nil
	}

	imgGen := d.imageGenerator()
	genCtx, cancelGen := context.WithCancelCause(ctx)
	defer cancelGen(nil)

	var (
		stateMu   sync.Mutex
		curViz    = current
		remaining = len(pendingIdx)
	)

	generateIcon := func(idx int) {
		spec := icons[idx]
		f13Req := svggen.Request{
			SessionID: job.req.SessionID,
			TopicID:   job.req.TopicID,
			Title:     spec.Alt,
			Prompt:    htmlgen.F13Prompt(spec.Prompt, spec.Format),
			Style:     svggen.StyleCard,
			Photo:     spec.Format == "photo" || spec.Format == "pixel_art",
		}
		var (
			asset *canvas.Asset
			w, h  int
		)
		genErr := genCtx.Err()
		if genErr == nil {
			var res svggen.Result
			res, genErr = imgGen.Generate(genCtx, f13Req)
			if genErr == nil {
				asset, w, h, genErr = d.storeInfographicIcon(genCtx, job.req, spec, f13Req.Prompt, res)
			}
		}

		stateMu.Lock()
		defer stateMu.Unlock()
		if errors.Is(context.Cause(genCtx), canvas.ErrVizVersionChanged) || errors.Is(context.Cause(genCtx), canvas.ErrVizNotFound) {
			return
		}

		if genErr != nil {
			log.Warn("infographic F13 icon generation failed", "icon_id", spec.ID, "asset_id", spec.AssetID, "error", genErr)
			icons[idx].Status = htmlgen.ImageStatusFailed
			icons[idx].Error = failureDetail(genErr)
		} else {
			icons[idx].Status = htmlgen.ImageStatusReady
			icons[idx].ContentURL = asset.ContentURL
			icons[idx].Width = w
			icons[idx].Height = h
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
		dataBytes, merr := json.Marshal(infographic.Data{
			Spec:  plan.Spec,
			Icons: icons,
		})
		if merr != nil {
			log.Warn("could not marshal updated infographic data", "error", merr)
			return
		}
		nextViz, uerr := job.eng.UpdateProgressiveVizIfVersion(context.WithoutCancel(ctx), canvas.KindInfographic, curViz.ID, curViz.Version, "", "", dataBytes, nil, nextStatus)
		if uerr != nil {
			if errors.Is(uerr, canvas.ErrVizVersionChanged) || errors.Is(uerr, canvas.ErrVizNotFound) {
				cancelGen(uerr)
			} else {
				log.Warn("could not publish infographic icon progress", "icon_id", spec.ID, "error", uerr)
			}
			return
		}
		curViz = nextViz
	}
	// The first illustrated item leads. A component diagram starts with its root.
	lead := ""
	for _, item := range plan.Items {
		if item.IconID != "" && (plan.Layout != "hierarchy" || item.ParentID == "") {
			lead = item.IconID
			break
		}
	}
	if idx := slices.IndexFunc(pendingIdx, func(i int) bool { return icons[i].ID == lead }); idx >= 0 {
		generateIcon(pendingIdx[idx])
		pendingIdx = slices.Delete(pendingIdx, idx, idx+1)
	}
	var wg sync.WaitGroup
	for _, idx := range pendingIdx {
		wg.Go(func() { generateIcon(idx) })
	}
	wg.Wait()

	stateMu.Lock()
	finalViz := curViz
	stateMu.Unlock()
	return finalViz, nil
}

func (d Deps) storeInfographicIcon(ctx context.Context, req infographic.Request, spec htmlgen.ImageState, prompt string, result svggen.Result) (*canvas.Asset, int, int, error) {
	limit := d.MaxAssetBytes
	if limit <= 0 {
		limit = svgsafe.DefaultMaxBytes
	}
	if len(result.RasterPNG) > 0 && int64(len(result.RasterPNG)) <= limit {
		cfg, err := png.DecodeConfig(bytes.NewReader(result.RasterPNG))
		if err == nil && cfg.Width <= 2048 && cfg.Height <= 2048 {
			if _, err := png.Decode(bytes.NewReader(result.RasterPNG)); err == nil {
				return d.storeInfographicPNG(ctx, req, spec.AssetID, prompt, result, cfg.Width, cfg.Height)
			}
		}
	}
	return d.storePreallocatedSVG(ctx, req.SessionID, req.TopicID, spec.AssetID, spec.ContentURL, prompt, result)
}

func (d Deps) storeInfographicPNG(ctx context.Context, req infographic.Request, assetID, prompt string, result svggen.Result, width, height int) (*canvas.Asset, int, int, error) {
	key := blob.PNGAssetKey(req.SessionID, assetID)
	url, err := d.Blobs.URL(ctx, key)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("mcp: PNG asset URL: %w", err)
	}
	if result.Prompt != "" {
		prompt = result.Prompt
	}
	w, h := float64(width), float64(height)
	now := time.Now().UTC()
	asset := &canvas.Asset{
		ID: assetID, SessionID: req.SessionID, TopicID: &req.TopicID, Origin: canvas.AssetOriginAgent,
		Name: assetID + ".png", ContentType: "image/png", SizeBytes: int64(len(result.RasterPNG)),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(result.RasterPNG)), Width: &w, Height: &h,
		BlobKey: key, ContentURL: url, GenerationPrompt: prompt, CreatedAt: now, UpdatedAt: now,
	}
	if err := d.Blobs.Put(ctx, key, bytes.NewReader(result.RasterPNG), asset.ContentType); err != nil {
		return nil, 0, 0, fmt.Errorf("mcp: store PNG blob: %w", err)
	}
	if err := d.Assets.PutAsset(ctx, asset); err != nil {
		_ = d.Blobs.Delete(context.WithoutCancel(ctx), key)
		return nil, 0, 0, fmt.Errorf("mcp: persist PNG asset: %w", err)
	}
	return asset, width, height, nil
}

func registerInfographicTool(r *Registry, d Deps, getEngine func(context.Context, string) (*canvas.Engine, error)) {
	r.Register(Tool{
		Name:        "generate_infographic",
		Description: "Generate a structured D3 infographic (steps, lists, comparisons, quadrants, funnels, timelines, hierarchies, or bar charts) with separate F13 illustrations. Publishes the layout, then the lead drawing, then each remaining drawing as it completes. F13 photo illustrations use real PNG pixels when available. Pass viz_id + edit to revise an existing infographic in place while reusing unchanged illustrations.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "prompt"],
			"properties": {
				"topic_id": {"type": "string"},
				"viz_id": {"type": "string", "description": "Existing infographic viz_id to revise in place."},
				"edit": {"type": "string", "description": "With viz_id: the change requested, close to the user's words."},
				"title": {"type": "string"},
				"prompt": {"type": "string", "description": "What to visualize: items, facts, numbers, relationships, and desired infographic structure."},
				"design_brief": {"type": "string", "description": "Optional layout or visual style guidance (e.g. horizontal arrow list, binary comparison, SWOT, funnel, timeline, mind map)."}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID     string `json:"topic_id"`
				VizID       string `json:"viz_id"`
				Edit        string `json:"edit"`
				Title       string `json:"title"`
				Prompt      string `json:"prompt"`
				DesignBrief string `json:"design_brief"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			if d.imageGenerator() == nil {
				return nil, fmt.Errorf("mcp: image generator not configured")
			}
			if d.Blobs == nil {
				return nil, fmt.Errorf("mcp: blob store not configured")
			}
			if d.Assets == nil {
				return nil, fmt.Errorf("mcp: asset store not configured")
			}
			eng, err := getEngine(ctx, sessionID)
			if err != nil {
				return nil, err
			}

			var findings []research.Finding
			foundTopic := false
			for _, t := range eng.Topics() {
				if t.ID == in.TopicID {
					foundTopic = true
					findings = t.Research
					break
				}
			}
			if !foundTopic {
				return nil, fmt.Errorf("%w: %s", canvas.ErrTopicNotFound, in.TopicID)
			}

			var (
				previous *infographic.Data
				pending  canvas.Viz
			)
			if in.VizID != "" {
				existing, err := eng.GetVizVersion(ctx, in.VizID, 0)
				if err != nil {
					return nil, err
				}
				if existing.Removed || existing.TopicID != in.TopicID {
					return nil, fmt.Errorf("%w in topic %q: %q", canvas.ErrVizNotFound, in.TopicID, in.VizID)
				}
				previous = storedInfographicData(existing.Data)
				pending, err = eng.MarkVizGenerating(ctx, in.VizID)
				if errors.Is(err, canvas.ErrVizGenerating) {
					return generatingResult(existing, true)
				}
				if err != nil {
					return nil, err
				}
			} else {
				if d.BackgroundContext != nil {
					if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok {
						return generatingResult(dup, true)
					}
				}
				pending, err = eng.CreatePendingViz(ctx, in.TopicID, canvas.KindInfographic, in.Title)
				if err != nil {
					return nil, err
				}
			}

			job := infographicJob{
				eng: eng,
				req: infographic.Request{
					SessionID:   sessionID,
					TopicID:     in.TopicID,
					Title:       in.Title,
					Prompt:      in.Prompt,
					DesignBrief: in.DesignBrief,
					Findings:    findings,
					Edit:        in.Edit,
					Previous:    previous,
				},
			}

			if d.BackgroundContext == nil {
				finalViz, err := d.runInfographicJob(ctx, job, pending)
				if err != nil {
					return nil, err
				}
				return json.Marshal(map[string]any{
					"viz_id":  finalViz.ID,
					"version": finalViz.Version,
					"status":  finalViz.Status,
				})
			}

			go func() {
				jobCtx, cancel := context.WithTimeout(d.BackgroundContext, infographicGenerationTimeout)
				defer cancel()
				_, _ = d.runInfographicJob(jobCtx, job, pending)
			}()
			return generatingResult(pending, false)
		},
	})
}
