package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/logo"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

// infographicGenerationTimeout bounds one infographic job (layout planning + parallel F13 icons).
const infographicGenerationTimeout = 4 * time.Minute

type infographicJob struct {
	eng *canvas.Engine
	req infographic.Request
	// early is the start_page announcement this job takes over: its hero may already be drawing.
	early *announcedInfographic
	// pictures are the stored pictures this page may show, by asset id (see document_images.go).
	pictures map[string]htmlgen.ImageState
}

// drawnImage is the outcome of one F13 drawing.
type drawnImage struct {
	asset *canvas.Asset
	w, h  int
	err   error
}

// drawInfographicImage generates and stores one illustration into its pre-allocated slot.
// A slot naming a logo shows the brand's real mark when one is found, and is drawn
// from its prompt otherwise. A hero takes the next free F13 slot ahead of queued item drawings.
func (d Deps) drawInfographicImage(ctx context.Context, req infographic.Request, spec htmlgen.ImageState, hero bool) drawnImage {
	if err := ctx.Err(); err != nil {
		return drawnImage{err: err}
	}
	if spec.Logo != "" && d.Logos != nil {
		svg, err := d.Logos.Logo(ctx, spec.Logo)
		if err == nil {
			res := svggen.Result{SVG: svg, Name: spec.Logo + ".svg", Alt: spec.Alt, Prompt: logoPromptPrefix + spec.Logo}
			asset, w, h, err := d.storeInfographicIcon(ctx, req, spec, res.Prompt, res)
			if err == nil {
				return drawnImage{asset: asset, w: w, h: h}
			}
			slog.Warn("infographic logo not stored; drawing instead", "session_id", req.SessionID, "logo", spec.Logo, "error", err)
		} else if !errors.Is(err, logo.ErrNotFound) {
			slog.Warn("infographic logo fetch failed; drawing instead", "session_id", req.SessionID, "logo", spec.Logo, "error", err)
		}
		if err := ctx.Err(); err != nil {
			return drawnImage{err: err}
		}
	}
	f13Req := svggen.Request{
		SessionID: req.SessionID,
		TopicID:   req.TopicID,
		Title:     spec.Alt,
		Prompt:    htmlgen.F13Prompt(spec.Prompt, spec.Format),
		Style:     svggen.StyleCard,
	}
	if hero {
		f13Req.Priority = svggen.PriorityHero
	}
	res, err := d.imageGenerator().Generate(ctx, f13Req)
	if err != nil {
		return drawnImage{err: err}
	}
	asset, w, h, err := d.storeInfographicIcon(ctx, req, spec, f13Req.Prompt, res)
	return drawnImage{asset: asset, w: w, h: h, err: err}
}

// newImageSlot allocates the asset id and URL an illustration will be stored under.
func (d Deps) newImageSlot(ctx context.Context, sessionID string, spec htmlgen.ImageSpec) (htmlgen.ImageState, error) {
	assetID := ids.NewAsset()
	contentURL, err := d.Blobs.URL(ctx, blob.AssetKey(sessionID, assetID))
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
		Logo:       spec.Logo,
		Status:     htmlgen.ImageStatusGenerating,
	}, nil
}

// announcedInfographic is an infographic start_page put on the canvas before research
// finished. Its hero illustration starts drawing at announcement, so the slowest part of
// the page (an F13 drawing, 20–40 s) overlaps the research instead of following it.
type announcedInfographic struct {
	heroPrompt string
	hero       *htmlgen.ImageState
	result     chan drawnImage
}

// announcedInfographics maps a pending infographic's viz id to its announcement until
// generate_infographic takes it over (or the announcement times out).
var announcedInfographics sync.Map

// announceInfographic puts a titled infographic placeholder on the canvas and, given a
// hero prompt, starts drawing the hero right away.
func (d Deps) announceInfographic(ctx context.Context, eng *canvas.Engine, sessionID, topicID, title, heroPrompt string) (canvas.Viz, error) {
	v, err := eng.CreatePendingViz(ctx, topicID, canvas.KindInfographic, title)
	if err != nil {
		return canvas.Viz{}, err
	}
	a := &announcedInfographic{}
	bg := d.BackgroundContext
	if hero, ok := infographic.HeroSpec(heroPrompt, title); ok && bg != nil {
		if st, err := d.newImageSlot(ctx, sessionID, hero); err != nil {
			slog.Warn("announced infographic hero URL allocation failed", "viz_id", v.ID, "error", err)
		} else {
			a.heroPrompt, a.hero, a.result = hero.Prompt, &st, make(chan drawnImage, 1)
			req := infographic.Request{SessionID: sessionID, TopicID: topicID, Title: title}
			go func() {
				drawCtx, cancel := context.WithTimeout(bg, infographicGenerationTimeout)
				defer cancel()
				a.result <- d.drawInfographicImage(drawCtx, req, st, true)
			}()
		}
	}
	announcedInfographics.Store(v.ID, a)
	if bg != nil {
		// An announcement the agent never follows up must not spin forever.
		time.AfterFunc(infographicGenerationTimeout, func() {
			if _, ok := announcedInfographics.LoadAndDelete(v.ID); ok {
				_, _ = eng.FailViz(context.WithoutCancel(bg), v.ID, v.Version, "the page was announced but its infographic was never generated")
			}
		})
	}
	return v, nil
}

// claimAnnouncedInfographic hands an announcement to the generate_infographic call that
// fills it, at most once.
func claimAnnouncedInfographic(vizID string) *announcedInfographic {
	if a, ok := announcedInfographics.LoadAndDelete(vizID); ok {
		return a.(*announcedInfographic)
	}
	return nil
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
				reuse[iconReuseKey(prev.Format, prev.Prompt, prev.Logo)] = prev
			}
		}
	}
	// reused returns a ready state for a slot that needs no drawing: a stored
	// picture named by an "asset:" prompt, or an unchanged earlier drawing.
	reused := func(spec htmlgen.ImageSpec) (htmlgen.ImageState, bool) {
		if id, ok := assetIDOfPrompt(spec.Prompt); ok {
			if pic, ok := job.pictures[id]; ok {
				if spec.Alt != "" {
					pic.Alt = spec.Alt
				}
				return pic, true
			}
		}
		prev, ok := reuse[iconReuseKey(spec.Format, spec.Prompt, spec.Logo)]
		return prev, ok
	}

	genCtx, cancelGen := context.WithCancelCause(ctx)
	defer cancelGen(nil)

	draw := func(spec htmlgen.ImageState, hero bool) drawnImage {
		return d.drawInfographicImage(genCtx, job.req, spec, hero)
	}
	newSlot := func(spec htmlgen.ImageSpec) (htmlgen.ImageState, error) {
		return d.newImageSlot(ctx, job.req.SessionID, spec)
	}

	// A hero prompt from the caller starts drawing now, while the layout is planned:
	// planning takes several seconds that the lead illustration would otherwise wait out.
	var (
		earlyHero   *htmlgen.ImageState
		earlyResult chan drawnImage
	)
	if a := job.early; a != nil && a.hero != nil {
		// start_page began this hero while the agent was still researching.
		earlyHero, earlyResult = a.hero, a.result
		job.req.HeroPrompt = a.heroPrompt
	} else if hero, ok := infographic.HeroSpec(job.req.HeroPrompt, job.req.Title); ok {
		if _, ok := reused(hero); !ok {
			if st, err := newSlot(hero); err != nil {
				log.Warn("infographic hero URL allocation failed", "error", err)
			} else {
				earlyHero, earlyResult = &st, make(chan drawnImage, 1)
				go func() { earlyResult <- draw(st, true) }()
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
	// An "asset:" icon naming a picture this page wasn't given would go to F13 as a prompt.
	if dropped := plan.DropIcons(func(icon htmlgen.ImageSpec) bool {
		if _, isPicture := assetIDOfPrompt(icon.Prompt); !isPicture {
			return false
		}
		_, ok := reused(icon)
		return !ok
	}); len(dropped) > 0 {
		log.Info("infographic unknown pictures dropped", "icons", dropped)
	}
	// Every drawing in flight slows the others: over the cap the page keeps its hero and
	// shows the items without drawings. Reused drawings are free.
	if dropped := plan.CapIllustrations(infographic.MaxDrawnIllustrations, func(icon htmlgen.ImageSpec) bool {
		_, ok := reused(icon)
		return ok
	}); len(dropped) > 0 {
		log.Info("infographic illustrations capped", "max", infographic.MaxDrawnIllustrations, "dropped", dropped)
	}
	// Maps pin each place to its researched street address rather than the model's guess.
	// Geocoding is rate-limited (about a second per address), so when the planner already
	// placed some items the map is published with those guesses at once and the located
	// pins follow as an update, alongside the drawings.
	var locate *infographic.Spec
	if plan.Layout == "map" {
		guessed := make([]infographic.Item, 0, len(plan.Items))
		for _, item := range plan.Items {
			if item.Lat != nil && item.Lon != nil {
				guessed = append(guessed, item)
			}
		}
		if d.Geocoder != nil && len(guessed) > 0 {
			full := plan.Spec
			full.Items = slices.Clone(plan.Items)
			locate = &full
			plan.Items = guessed
		} else {
			notes, err := infographic.Locate(ctx, d.Geocoder, &plan.Spec)
			if len(notes) > 0 {
				log.Info("infographic map located", "notes", notes)
			}
			if err != nil {
				return fail("location", err)
			}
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
		if prev, ok := reused(spec); ok {
			st = htmlgen.ImageState{
				ID:         spec.ID,
				AssetID:    prev.AssetID,
				ContentURL: prev.ContentURL,
				Alt:        spec.Alt,
				Prompt:     spec.Prompt,
				Format:     spec.Format,
				Logo:       spec.Logo,
				Status:     htmlgen.ImageStatusReady,
				Width:      prev.Width,
				Height:     prev.Height,
			}
			if st.Alt == "" {
				st.Alt = prev.Alt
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
		"icons", len(icons), "drawing", drawing, "hero_started_early", heroIdx >= 0, "locating", locate != nil)
	if drawing == 0 && locate == nil {
		return current, nil
	}

	var (
		stateMu   sync.Mutex
		curViz    = current
		remaining = drawing
	)
	// republish writes the current spec and icon states as a new revision; stateMu held.
	republish := func(what string) {
		nextStatus := canvas.VizGenerating
		if remaining == 0 {
			nextStatus = canvas.VizReady
		}
		dataBytes, merr := json.Marshal(infographic.Data{Spec: plan.Spec, Icons: icons})
		if merr != nil {
			log.Warn("could not marshal updated infographic data", "error", merr)
			return
		}
		nextViz, uerr := job.eng.UpdateProgressiveVizIfVersion(context.WithoutCancel(ctx), canvas.KindInfographic, curViz.ID, curViz.Version, "", "", dataBytes, nil, nextStatus)
		if uerr != nil {
			if errors.Is(uerr, canvas.ErrVizVersionChanged) || errors.Is(uerr, canvas.ErrVizNotFound) {
				cancelGen(uerr)
			} else {
				log.Warn("could not publish infographic progress", "update", what, "error", uerr)
			}
			return
		}
		curViz = nextViz
	}

	// publish records one finished drawing as a new visualization revision.
	publish := func(idx int, res drawnImage) {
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
		republish("icon " + spec.ID)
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
	if locate != nil {
		wg.Go(func() {
			notes, lerr := infographic.Locate(genCtx, d.Geocoder, locate)
			if len(notes) > 0 {
				log.Info("infographic map located", "notes", notes)
			}
			stateMu.Lock()
			defer stateMu.Unlock()
			if lerr != nil || context.Cause(genCtx) != nil {
				return // keep the planner's pins
			}
			placed := plan.Spec
			placed.Items = locate.Items
			if err := placed.Validate(); err != nil {
				log.Warn("located map failed validation; keeping planner pins", "error", err)
				return
			}
			plan.Spec = placed
			republish("map pins")
		})
	}
	// F13 sometimes answers several prompts on a page it can't draw with one and
	// the same unrelated picture. The first copy to land keeps it; a later one is
	// drawn again once, and fails (a monogram) if it comes back the same.
	var (
		seenMu sync.Mutex
		seen   = map[string]int{} // drawing SHA-256 → icon index that has it
	)
	unique := func(idx int, res drawnImage) drawnImage {
		for attempt := 0; ; attempt++ {
			if res.err != nil || res.asset == nil || res.asset.SHA256 == "" ||
				strings.HasPrefix(res.asset.GenerationPrompt, logoPromptPrefix) {
				return res
			}
			seenMu.Lock()
			owner, dup := seen[res.asset.SHA256]
			if !dup {
				seen[res.asset.SHA256] = idx
			}
			seenMu.Unlock()
			if !dup || owner == idx {
				return res
			}
			log.Warn("infographic drawing duplicates another on the page", "icon_id", icons[idx].ID,
				"same_as", icons[owner].ID, "attempt", attempt+1)
			if attempt == 1 {
				return drawnImage{err: errDuplicateDrawing}
			}
			res = draw(icons[idx], icons[idx].ID == plan.HeroIconID)
		}
	}
	if heroIdx >= 0 {
		wg.Go(func() { publish(heroIdx, unique(heroIdx, <-earlyResult)) })
	}
	for _, idx := range pendingIdx {
		wg.Go(func() { publish(idx, unique(idx, draw(icons[idx], icons[idx].ID == plan.HeroIconID))) })
	}
	wg.Wait()

	stateMu.Lock()
	finalViz := curViz
	stateMu.Unlock()
	log.Info("infographic drawings finished", "total_ms", time.Since(jobStart).Milliseconds(), "drawn", drawing)
	return finalViz, nil
}

// errDuplicateDrawing fails a slot whose drawing twice came back identical to
// another illustration on the same page.
var errDuplicateDrawing = errors.New("the illustrator returned the same picture as another illustration on this page")

// logoPromptPrefix records, as an asset's generation prompt, which logo it holds.
const logoPromptPrefix = "logo:"

// iconReuseKey identifies an earlier drawing an edit can keep: same prompt, format and logo.
func iconReuseKey(format, prompt, logoSlug string) string {
	return htmlReuseKey(format, prompt) + "\x00" + logoSlug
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
				"hero_prompt": {"type": "string", "description": "Art direction for the page's large lead illustration: one wide scene that captures the topic, with its style (medium, palette, lighting); plain light background, no text. It starts drawing at once, while the layout is planned, so the first picture appears sooner. Omit when revising unless the lead picture should change."},
				"hero_asset_id": {"type": "string", "description": "Lead the page with a stored picture (a_…, from a dropped document) instead of a drawing; leave hero_prompt out."},
				"images": {"type": "array", "description": "Stored pictures (from a dropped document) the page may show on its items as they are, not redrawn. Say in prompt which item each belongs to.", "items": {"type": "object", "required": ["asset_id"], "properties": {"asset_id": {"type": "string"}, "caption": {"type": "string", "description": "What the picture shows"}}}}
			}
		}`),
		Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (json.RawMessage, error) {
			var in struct {
				TopicID     string        `json:"topic_id"`
				VizID       string        `json:"viz_id"`
				Edit        string        `json:"edit"`
				Title       string        `json:"title"`
				Prompt      string        `json:"prompt"`
				DesignBrief string        `json:"design_brief"`
				HeroPrompt  string        `json:"hero_prompt"`
				HeroAssetID string        `json:"hero_asset_id"`
				Images      []docImageArg `json:"images"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			pictures, offered, err := d.resolvePictures(ctx, sessionID, in.Images, in.HeroAssetID)
			if err != nil {
				return nil, err
			}
			if in.HeroAssetID != "" {
				in.HeroPrompt = assetPromptPrefix + strings.TrimSpace(in.HeroAssetID)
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
				early    *announcedInfographic
			)
			if in.VizID == "" && d.BackgroundContext != nil {
				// The page start_page announced under this title, if the viz_id was left out.
				if dup, ok := pendingVizByTitle(eng, in.TopicID, in.Title); ok {
					if early = claimAnnouncedInfographic(dup.ID); early == nil {
						return generatingResult(dup, true)
					}
					pending = dup
				}
			} else if in.VizID != "" {
				early = claimAnnouncedInfographic(in.VizID)
			}
			if early != nil && pending.ID == "" {
				// Fill the page start_page announced: it is already on the canvas, generating.
				if pending, err = eng.GetVizVersion(ctx, in.VizID, 0); err != nil {
					return nil, err
				}
			}
			if early != nil {
				if pending.Removed || pending.TopicID != in.TopicID {
					return nil, fmt.Errorf("%w in topic %q: %q", canvas.ErrVizNotFound, in.TopicID, pending.ID)
				}
			} else if in.VizID != "" {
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
					Pictures:    offered,
				},
				early:    early,
				pictures: pictures,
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
