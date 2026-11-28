// Package config loads runtime configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// Config holds all server configuration loaded from the environment.
// Keep defaults aligned with .env.example.
type Config struct {
	GeminiAPIKey  string
	AgentModel    string
	TavilyAPIKey  string
	F13APIKey     string
	F13BaseURL    string
	GradiumAPIKey string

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
		GeminiAPIKey:      envOr("GEMINI_API_KEY", ""),
		AgentModel:        envOr("AGENT_MODEL", "gemini-3-pro"),
		TavilyAPIKey:      envOr("TAVILY_API_KEY", ""),
		F13APIKey:         envOr("F13_API_KEY", ""),
		F13BaseURL:        envOr("F13_BASE_URL", "https://ls-espresso-openai-yezmxbhcwq-ew.a.run.app/v1"),
		GradiumAPIKey:     envOr("GRADIUM_API_KEY", ""),
		Port:              envOr("PORT", "8080"),
		MongoURI:          envOr("MONGO_URI", "mongodb://localhost:27017"),
		MongoDB:           envOr("MONGO_DB", "discussion_canvas"),
		StorageDriver:     envOr("STORAGE_DRIVER", "local"),
		AssetsDir:         envOr("ASSETS_DIR", "./data/assets"),
		AssetMaxBytes:     2097152,
		R2AccountID:       envOr("R2_ACCOUNT_ID", ""),
		R2AccessKeyID:     envOr("R2_ACCESS_KEY_ID", ""),
		R2SecretAccessKey: envOr("R2_SECRET_ACCESS_KEY", ""),
		R2Bucket:          envOr("R2_BUCKET", ""),
		R2PublicBaseURL:   envOr("R2_PUBLIC_BASE_URL", ""),
	}

	if raw := strings.TrimSpace(os.Getenv("ASSET_MAX_BYTES")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			return Config{}, fmt.Errorf("config: invalid ASSET_MAX_BYTES %q", raw)
		}
		cfg.AssetMaxBytes = v
	}

	if p, err := strconv.Atoi(cfg.Port); err != nil || p < 1 || p > 65535 {
		return Config{}, fmt.Errorf("config: invalid PORT %q", cfg.Port)
	}

	return cfg, nil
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
	if c.F13APIKey == "" {
		warnings = append(warnings, "F13_API_KEY is unset; svggen will use mock generator")
	}
	if c.GradiumAPIKey == "" {
		warnings = append(warnings, "GRADIUM_API_KEY is unset; live Gradium STT is unavailable")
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
		slog.Bool("has_gemini_key", c.GeminiAPIKey != ""),
		slog.Bool("has_tavily_key", c.TavilyAPIKey != ""),
		slog.Bool("has_f13_key", c.F13APIKey != ""),
		slog.Bool("has_gradium_key", c.GradiumAPIKey != ""),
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
