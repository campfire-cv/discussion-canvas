// Command server runs the Discussion Canvas backend HTTP/WebSocket server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/api"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/config"
	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}
	for _, w := range cfg.Validate() {
		logger.Warn("config warning", "detail", w)
	}
	// Log only the redacted view (no API keys, MongoDB URI or R2 credentials),
	// never the raw Config struct, so the record stays safe even if the
	// slog.LogValuer implementation is not resolved by the handler.
	logger.Info("starting server", "cfg", cfg.LogValue())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	st, client, err := store.ConnectMongo(connectCtx, cfg.MongoURI, cfg.MongoDB)
	cancelConnect()
	if err != nil {
		logger.Error("failed to connect to MongoDB", "error", err)
		os.Exit(1)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Disconnect(closeCtx)
	}()
	blobs, err := blob.New(cfg)
	if err != nil {
		logger.Error("failed to configure asset storage", "error", err)
		os.Exit(1)
	}

	engines := canvas.NewManager(st) // shared by REST and the WebSocket
	live, err := newLive(ctx, cfg, st, blobs, engines, logger)
	if err != nil {
		logger.Error("failed to set up live sessions", "error", err)
		os.Exit(1)
	}
	defer live.Close()

	// TODO(WP8): the remaining REST handlers (context, topics, transcript, assets…).
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           newMux(st, blobs, engines, live, cfg.DevPages),
		ReadHeaderTimeout: 10 * time.Second,
		// Request contexts end on SIGINT/SIGTERM, which closes open WebSockets
		// (Shutdown does not wait for hijacked connections).
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("server exited with error", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "error", err)
			os.Exit(1)
		}
	}
}

// newLive wires the session WebSocket: canvas engines, agent tools, the
// model and speech-to-text, each falling back to an offline mode without keys.
func newLive(ctx context.Context, cfg config.Config, st store.Store, blobs blob.BlobStore, engines *canvas.Manager, logger *slog.Logger) (*api.Live, error) {
	// Illustrated comparisons (and edits to them) need the Gemini planner on top of F13.
	rawGenerator := svggen.New(cfg)
	generator := rawGenerator
	var htmlPlanner htmlgen.Planner = htmlgen.NewMockPlanner()
	var infographicPlanner infographic.Planner = infographic.MockPlanner{}
	if cfg.GeminiAPIKey != "" {
		planner, err := agent.NewGemini(ctx, agent.GeminiOptions{APIKey: cfg.GeminiAPIKey, Model: agent.DefaultSVGPlannerModel, ThinkingLevel: agent.DefaultPlannerThinkingLevel})
		if err != nil {
			return nil, fmt.Errorf("configure visualization planner: %w", err)
		}
		htmlPlanner = agent.NewHTMLPlanner(planner)
		infographicPlanner = agent.NewInfographicPlanner(planner)
		if cfg.HasF13APIKey() {
			generator = agent.NewSVGComposer(planner, rawGenerator)
		}
	}
	searcher := research.New(cfg) // Tavily, or the mock without TAVILY_API_KEY
	extractor, _ := searcher.(research.Extractor)
	tools := mcp.NewRegistry()
	mcp.RegisterCanvasTools(tools, mcp.Deps{
		Engines:            engines,
		Searcher:           searcher,
		Extractor:          extractor,
		SVGGenerator:       generator,
		HTMLPlanner:        htmlPlanner,
		InfographicPlanner: infographicPlanner,
		Geocoder:           cfg.Geocoder(),
		Logos:              cfg.Logos(),
		ImageGenerator:     rawGenerator,
		Blobs:              blobs,
		Assets:             st,
		MaxAssetBytes:      cfg.AssetMaxBytes,
		BackgroundContext:  ctx,
	})

	var model agent.Model
	if cfg.GeminiAPIKey != "" {
		gm, err := agent.NewGemini(ctx, agent.GeminiOptions{APIKey: cfg.GeminiAPIKey, Model: cfg.AgentModel, ThinkingLevel: cfg.AgentThinking})
		if err != nil {
			return nil, err
		}
		model = gm
	} else {
		logger.Warn("GEMINI_API_KEY is unset: the agent will listen but never act")
		model = agent.NewScripted() // answers every turn with "nothing to do"
	}

	var tr speech.Transcriber
	switch cfg.STTDriver {
	case "gradium":
		tr = &speech.Gradium{Client: &speech.Client{APIKey: cfg.GradiumAPIKey, URL: speech.DefaultURL}, Logger: logger}
	case "script":
		sc, err := speech.LoadScript(cfg.STTScript)
		if err != nil {
			return nil, err
		}
		tr = sc
	}

	return api.NewLive(ctx, api.LiveDeps{
		Engines:        engines,
		Tools:          tools,
		Model:          model,
		Transcriber:    tr,
		LoopConfig:     LoopTiming(cfg),
		OriginPatterns: cfg.WSOrigins,
		Logger:         logger,
	}), nil
}

func newMux(st store.Store, blobs blob.BlobStore, engines *canvas.Manager, live *api.Live, devPages bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	api.RegisterSessionRoutes(mux, st, engines, blobs, live)
	api.RegisterVisualizationRoutes(mux, st, blobs)
	if live != nil {
		live.Register(mux)
		api.RegisterDocumentRoutes(mux, engines, blobs, st, live)
	}
	if devPages {
		api.RegisterDevPages(mux)
	}
	return mux
}

// LoopTiming maps the AGENT_* timing env settings onto agent.Config (zero
// values keep the agent defaults).
func LoopTiming(cfg config.Config) agent.Config {
	return agent.Config{
		QuietDuration:  time.Duration(cfg.AgentQuietMs) * time.Millisecond,
		MinWords:       cfg.AgentMinWords,
		MaxHold:        time.Duration(cfg.AgentMaxHoldMs) * time.Millisecond,
		LongSpeech:     time.Duration(cfg.AgentLongSpeechMs) * time.Millisecond,
		WaitForSpeaker: cfg.AgentWaitForSpeaker,
	}
}
