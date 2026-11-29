// Package config loads runtime configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/geocode"
	"github.com/yoavschneider/discussion-canvas/server/internal/logo"
)

// Config holds all server configuration loaded from the environment.
// Keep defaults aligned with .env.example.
type Config struct {
	GeminiAPIKey  string
	AgentModel    string
	AgentThinking string // AGENT_THINKING: low (default) | medium | high | minimal | default (= the model's own)
	// Agent turn timing (0 = the agent package defaults): pause after speech
	// before a turn (AGENT_QUIET_MS, 1200), new words that start one at once
	// (AGENT_MIN_WORDS, 25), longest live speech may hold one back (AGENT_MAX_HOLD_MS, 10000).
	AgentQuietMs   int
	AgentMinWords  int
	AgentMaxHoldMs int
	// AgentLongSpeechMs: an utterance this long without a pause gets an early
	// turn (AGENT_LONG_SPEECH_MS; 0 = 6000, negative = off).
	AgentLongSpeechMs int
	// AgentWaitForSpeaker (AGENT_WAIT_FOR_SPEAKER=1): hold the agent back while
	// someone is mid-sentence (see agent.Config.WaitForSpeaker). Default off.
	AgentWaitForSpeaker bool
	TavilyAPIKey        string
	// GeocoderURL is the Nominatim server for map addresses; "off" disables geocoding.
	GeocoderURL string
	// LogoURL is the Simple Icons CDN for real logos on infographic icons; "off" draws them instead.
	LogoURL    string
	F13APIKey  string // one key or a comma-separated list
	F13BaseURL string
	// F13MaxConcurrent bounds F13 requests in flight per key (0 = svggen's default).
	F13MaxConcurrent int
	// F13HedgeAfterMs: re-send a slow lead drawing on another key after this
	// many ms (F13_HEDGE_AFTER_MS; 0 = svggen's default 20000, negative = off).
	F13HedgeAfterMs int
	GradiumAPIKey   string
	// STTDriver picks speech-to-text for audio.start: "gradium", "script"
	// (replays STTScript, no mic or key needed) or "off". Empty = gradium if
	// GRADIUM_API_KEY is set, else off.
	STTDriver string
	STTScript string
	// WSOrigins are extra browser origins allowed to open the session
	// WebSocket (host patterns, e.g. "localhost:5173").
	WSOrigins []string
	// DevPages serves developer test pages such as /dev/mic (DEV_PAGES, default true).
	DevPages bool

	Port string

	MongoURI string
	MongoDB  string

	StorageDriver string
	AssetsDir     string
	AssetMaxBytes int64

	R2AccountID       string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2Bucket          string
	R2PublicBaseURL   string
}

// Load reads configuration from environment variables with defaults matching .env.example.
func Load() (Config, error) {
	cfg := Config{
		GeminiAPIKey:        envOr("GEMINI_API_KEY", ""),
		AgentModel:          envOr("AGENT_MODEL", "gemini-3.8-flash"),
		AgentThinking:       envOr("AGENT_THINKING", "low"),
		AgentQuietMs:        envInt("AGENT_QUIET_MS", 0),
		AgentMinWords:       envInt("AGENT_MIN_WORDS", 0),
		AgentMaxHoldMs:      envInt("AGENT_MAX_HOLD_MS", 0),
		AgentLongSpeechMs:   envIntSigned("AGENT_LONG_SPEECH_MS", 0),
		AgentWaitForSpeaker: envBool("AGENT_WAIT_FOR_SPEAKER"),
		TavilyAPIKey:        envOr("TAVILY_API_KEY", ""),
		GeocoderURL:         envOr("GEOCODER_URL", "https://nominatim.openstreetmap.org"),
		LogoURL:             envOr("LOGO_URL", logo.DefaultSimpleIconsURL),
		F13APIKey:           envOr("F13_API_KEY", ""),
		F13BaseURL:          envOr("F13_BASE_URL", "https://ls-espresso-openai-yezmxbhcwq-ew.a.run.app/v1"),
		F13MaxConcurrent:    envInt("F13_MAX_CONCURRENT", 0),
		F13HedgeAfterMs:     envIntSigned("F13_HEDGE_AFTER_MS", 0),
		GradiumAPIKey:       envOr("GRADIUM_API_KEY", ""),
		STTDriver:           envOr("STT_DRIVER", ""),
		STTScript:           envOr("STT_SCRIPT", ""),
		WSOrigins:           splitList(envOr("WS_ORIGINS", "localhost:5173,127.0.0.1:5173")),
		DevPages:            envOr("DEV_PAGES", "true") != "false",
		Port:                envOr("PORT", "8080"),
		MongoURI:            envOr("MONGO_URI", "mongodb://localhost:27017"),
		MongoDB:             envOr("MONGO_DB", "discussion_canvas"),
		StorageDriver:       envOr("STORAGE_DRIVER", "local"),
		AssetsDir:           envOr("ASSETS_DIR", "./data/assets"),
		AssetMaxBytes:       2097152,
		R2AccountID:         envOr("R2_ACCOUNT_ID", ""),
		R2AccessKeyID:       envOr("R2_ACCESS_KEY_ID", ""),
		R2SecretAccessKey:   envOr("R2_SECRET_ACCESS_KEY", ""),
		R2Bucket:            envOr("R2_BUCKET", ""),
		R2PublicBaseURL:     envOr("R2_PUBLIC_BASE_URL", ""),
	}

	if raw := strings.TrimSpace(os.Getenv("ASSET_MAX_BYTES")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			return Config{}, fmt.Errorf("config: invalid ASSET_MAX_BYTES %q", raw)
		}
		cfg.AssetMaxBytes = v
	}

	if cfg.STTDriver == "" {
		cfg.STTDriver = "off"
		if cfg.GradiumAPIKey != "" {
			cfg.STTDriver = "gradium"
		}
	}
	switch cfg.STTDriver {
	case "gradium", "off":
	case "script":
		if cfg.STTScript == "" {
			return Config{}, fmt.Errorf("config: STT_DRIVER=script needs STT_SCRIPT")
		}
	default:
		return Config{}, fmt.Errorf("config: invalid STT_DRIVER %q (gradium, script or off)", cfg.STTDriver)
	}

	if p, err := strconv.Atoi(cfg.Port); err != nil || p < 1 || p > 65535 {
		return Config{}, fmt.Errorf("config: invalid PORT %q", cfg.Port)
	}

	return cfg, nil
}

// F13Keys returns the distinct configured F13 keys in rotation order.
func (c Config) F13Keys() []string {
	var keys []string
	for _, key := range splitList(c.F13APIKey) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// HasF13APIKey reports whether any F13 keys are configured.
func (c Config) HasF13APIKey() bool {
	return len(c.F13Keys()) > 0
}

// Validate returns human-readable warnings for missing optional credentials or
// fallback modes (for example, mock research when TAVILY_API_KEY is unset).
func (c Config) Validate() []string {
	var warnings []string
	if c.GeminiAPIKey == "" {
		warnings = append(warnings, "GEMINI_API_KEY is unset; Gemini LLM client will fail unless a scripted model is used")
	}
	if c.TavilyAPIKey == "" {
		warnings = append(warnings, "TAVILY_API_KEY is unset; research will use mock fixtures")
	}
	if !c.HasF13APIKey() {
		warnings = append(warnings, "F13_API_KEY is unset; svggen will use mock generator")
	}
	switch {
	case c.STTDriver == "gradium" && c.GradiumAPIKey == "":
		warnings = append(warnings, "STT_DRIVER=gradium but GRADIUM_API_KEY is unset; audio.start will fail")
	case c.STTDriver == "off":
		warnings = append(warnings, "speech-to-text is off (no GRADIUM_API_KEY); audio.start answers stt_unavailable")
	}
	if c.StorageDriver == "r2" {
		if c.R2AccountID == "" || c.R2AccessKeyID == "" || c.R2SecretAccessKey == "" || c.R2Bucket == "" {
			warnings = append(warnings, "STORAGE_DRIVER=r2 but one or more R2_* variables are unset")
		}
	}
	return warnings
}

// LogValue redacts secret fields when Config is logged with slog.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("agent_model", c.AgentModel),
		slog.String("agent_thinking", c.AgentThinking),
		slog.Int("agent_quiet_ms", c.AgentQuietMs),
		slog.Int("agent_min_words", c.AgentMinWords),
		slog.Bool("has_gemini_key", c.GeminiAPIKey != ""),
		slog.Bool("has_tavily_key", c.TavilyAPIKey != ""),
		slog.Bool("has_f13_key", c.HasF13APIKey()),
		slog.Bool("has_gradium_key", c.GradiumAPIKey != ""),
		slog.String("stt_driver", c.STTDriver),
		slog.String("port", c.Port),
		slog.String("mongo_db", c.MongoDB),
		slog.String("storage_driver", c.StorageDriver),
		slog.String("assets_dir", c.AssetsDir),
		slog.Int64("asset_max_bytes", c.AssetMaxBytes),
	)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Geocoder returns the configured address geocoder, or nil when GEOCODER_URL is "off".
func (c Config) Geocoder() geocode.Geocoder {
	if strings.EqualFold(strings.TrimSpace(c.GeocoderURL), "off") {
		return nil
	}
	return geocode.NewNominatim(c.GeocoderURL)
}

// Logos returns the configured logo source, or nil when LOGO_URL is "off".
func (c Config) Logos() logo.Source {
	if strings.EqualFold(strings.TrimSpace(c.LogoURL), "off") {
		return nil
	}
	return logo.NewSimpleIcons(c.LogoURL)
}

// envBool reads 1/true/yes/on (any case) as true; anything else is false.
func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// envIntSigned reads an integer (negative allowed); anything else gives fallback.
func envIntSigned(key string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return fallback
	}
	return n
}

// envInt reads a non-negative integer; anything else gives fallback.
func envInt(key string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil || n < 0 {
		return fallback
	}
	return n
}
