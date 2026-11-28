package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
//  4. Generate every illustration in parallel, lead first in launch order. Publish each
//     completed slot as its own visualization revision.
func (d Deps) runInfographicJob(ctx context.Context, job infographicJob, pending canvas.Viz) (canvas.Viz, error) {
	log := slog.With("session_id", pending.SessionID, "viz_id", pending.ID)
	jobStart := time.Now()
	fail := func(stage string, err error) (canvas.Viz, error) {
		log.Warn("infographic "+stage+" failed", "error", err)
		if _, ferr := job.eng.FailViz(context.WithoutCancel(ctx), pending.ID, pending.Version, failureDetail(err)); ferr != nil &&
			!errors.Is(ferr, canvas.ErrVizVersionChanged) && !errors.Is(ferr, canvas.ErrVizNotFound) {
			log.Warn("could not record infographic "+stage+" failure", "error", ferr)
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

	imgGen := d.imageGenerator()
	genCtx, cancelGen := context.WithCancelCause(ctx)
	defer cancelGen(nil)

	// draw generates and stores one illustration.
	type drawn struct {
		asset *canvas.Asset
		w, h  int
		err   error
	}
	draw := func(spec htmlgen.ImageState) drawn {
		if err := genCtx.Err(); err != nil {
			return drawn{err: err}
		}
		f13Req := svggen.Request{
			SessionID: job.req.SessionID,
			TopicID:   job.req.TopicID,
			Title:     spec.Alt,
			Prompt:    htmlgen.F13Prompt(spec.Prompt, spec.Format),
			Style:     svggen.StyleCard,
		}
		res, err := imgGen.Generate(genCtx, f13Req)
		if err != nil {
			return drawn{err: err}
		}
		asset, w, h, err := d.storeInfographicIcon(genCtx, job.req, spec, f13Req.Prompt, res)
		return drawn{asset: asset, w: w, h: h, err: err}
	}
	newSlot := func(spec htmlgen.ImageSpec) (htmlgen.ImageState, error) {
		assetID := ids.NewAsset()
		contentURL, err := d.Blobs.URL(ctx, blob.AssetKey(job.req.SessionID, assetID))
		if err != nil {
			return htmlgen.ImageState{}, err
		}
		return htmlgen.ImageState{
			ID:         spec.ID,
			AssetID:    assetID,
			ContentURL: contentURL,
			Alt:        spec.Alt,
			Prompt:     spec.Prompt,
			Format:     spec.Format,
			Status:     htmlgen.ImageStatusGenerating,
		}, nil
	}

	// A hero prompt from the caller starts drawing now, while the layout is planned:
	// planning takes several seconds that the lead illustration would otherwise wait out.
	var (
		earlyHero   *htmlgen.ImageState
		earlyResult chan drawn
	)
	if hero, ok := infographic.HeroSpec(job.req.HeroPrompt, job.req.Title); ok {
		if _, reused := reuse[htmlReuseKey(hero.Format, hero.Prompt)]; !reused {
			if st, err := newSlot(hero); err != nil {
				log.Warn("infographic hero URL allocation failed", "error", err)
			} else {
				earlyHero, earlyResult = &st, make(chan drawn, 1)
				go func() { earlyResult <- draw(st) }()
			}
		}
	}

	plan, err := d.InfographicPlanner.Plan(ctx, job.req)
	if err != nil {
		return fail("planning", err)
	}
	plan.SetHero(job.req.HeroPrompt, job.req.Title)
	if err := plan.Validate(); err != nil {
		return fail("validation", err)
	}
	if plan.Layout == "map" {
		// Pin each place to its researched street address rather than the model's guess.
		notes, err := infographic.Locate(ctx, d.Geocoder, &plan.Spec)
		if len(notes) > 0 {
			log.Info("infographic map located", "notes", notes)
		}
		if err != nil {
			return fail("location", err)
		}
		if err := plan.Validate(); err != nil {
			return fail("validation", err)
		}
	}
	planMs := time.Since(jobStart).Milliseconds()

	icons := make([]htmlgen.ImageState, 0, len(plan.Icons))
	pendingIdx := make([]int, 0, len(plan.Icons))
	heroIdx := -1 // slot of the hero already being drawn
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
		} else if earlyHero != nil && heroIdx < 0 && spec.ID == plan.HeroIconID &&
			spec.Prompt == earlyHero.Prompt && spec.Format == earlyHero.Format {
			st = *earlyHero
			st.ID, st.Alt = spec.ID, spec.Alt
			heroIdx = len(icons)
		} else {
			var err error
			if st, err = newSlot(spec); err != nil {
				return fail("icon URL allocation", err)
			}
			pendingIdx = append(pendingIdx, len(icons))
		}
		icons = append(icons, st)
	}
	drawing := len(pendingIdx)
	if heroIdx >= 0 {
		drawing++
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
	if drawing > 0 {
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

	log.Info("infographic layout published", "plan_ms", planMs, "layout", plan.Layout,
		"icons", len(icons), "drawing", drawing, "hero_started_early", heroIdx >= 0)
	if drawing == 0 {
		return current, nil
	}

	var (
		stateMu   sync.Mutex
		curViz    = current
		remaining = drawing
	)

	// publish records one finished drawing as a new visualization revision.
	publish := func(idx int, res drawn) {
		spec := icons[idx]
		asset, w, h, genErr := res.asset, res.w, res.h, res.err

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
	// Launch it first so it usually takes the first F13 request slot, but don't wait for it:
	// every drawing runs at once, so the whole set takes about one drawing's time.
	if idx := slices.IndexFunc(pendingIdx, func(i int) bool { return icons[i].ID == lead }); idx > 0 {
		pendingIdx[0], pendingIdx[idx] = pendingIdx[idx], pendingIdx[0]
	}
	var wg sync.WaitGroup
	if heroIdx >= 0 {
		wg.Go(func() { publish(heroIdx, <-earlyResult) })
	}
	for _, idx := range pendingIdx {
		wg.Go(func() { publish(idx, draw(icons[idx])) })
	}
	wg.Wait()

	stateMu.Lock()
	finalViz := curViz
	stateMu.Unlock()
	log.Info("infographic drawings finished", "total_ms", time.Since(jobStart).Milliseconds(), "drawn", drawing)
	return finalViz, nil
}

func (d Deps) storeInfographicIcon(ctx context.Context, req infographic.Request, spec htmlgen.ImageState, prompt string, result svggen.Result) (*canvas.Asset, int, int, error) {
	return d.storePreallocatedSVG(ctx, req.SessionID, req.TopicID, spec.AssetID, spec.ContentURL, prompt, result)
}

func registerInfographicTool(r *Registry, d Deps, getEngine func(context.Context, string) (*canvas.Engine, error)) {
	r.Register(Tool{
		Name:        "generate_infographic",
		Description: "Generate a structured D3 infographic (steps, lists, comparisons, quadrants, funnels, timelines, hierarchies, or bar charts) with separate F13 illustrations. Publishes the layout, then each drawing as it completes (all are drawn at once). Pass hero_prompt so the lead illustration starts drawing immediately. Pass viz_id + edit to revise an existing infographic in place while reusing unchanged illustrations.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"required": ["topic_id", "title", "prompt"],
			"properties": {
				"topic_id": {"type": "string"},
				"viz_id": {"type": "string", "description": "Existing infographic viz_id to revise in place."},
				"edit": {"type": "string", "description": "With viz_id: the change requested, close to the user's words."},
				"title": {"type": "string"},
				"prompt": {"type": "string", "description": "What to visualize: items, facts, numbers, relationships, and desired infographic structure."},
				"design_brief": {"type": "string", "description": "Optional layout or visual style guidance (e.g. horizontal arrow list, binary comparison, SWOT, funnel, timeline, mind map)."},
				"hero_prompt": {"type": "string", "description": "Art direction for the page's large lead illustration: one wide scene that captures the topic, with its style (medium, palette, lighting); plain light background, no text. It starts drawing at once, while the layout is planned, so the first picture appears sooner. Omit when revising unless the lead picture should change."}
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
				HeroPrompt  string `json:"hero_prompt"`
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
					HeroPrompt:  in.HeroPrompt,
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
