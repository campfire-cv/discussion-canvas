package config

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	for _, k := range []string{
		"GEMINI_API_KEY", "AGENT_MODEL", "TAVILY_API_KEY", "F13_API_KEY",
		"F13_API_KEYS", "F13_BASE_URL", "GRADIUM_API_KEY", "PORT", "MONGO_URI", "MONGO_DB",
		"STORAGE_DRIVER", "ASSETS_DIR", "ASSET_MAX_BYTES",
	} {
		t.Setenv(k, "")
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AgentModel != "gemini-3.8-flash" {
		t.Errorf("AgentModel = %q, want gemini-3.8-flash", cfg.AgentModel)
	}
	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want 8080", cfg.Port)
	}
	if cfg.MongoURI != "mongodb://localhost:27017" {
		t.Errorf("MongoURI = %q", cfg.MongoURI)
	}
	if cfg.MongoDB != "discussion_canvas" {
		t.Errorf("MongoDB = %q", cfg.MongoDB)
	}
	if cfg.AssetMaxBytes != 2097152 {
		t.Errorf("AssetMaxBytes = %d", cfg.AssetMaxBytes)
	}
	if warns := cfg.Validate(); len(warns) < 4 {
		t.Errorf("expected warnings for missing keys, got %v", warns)
	}
}

func TestLoadF13Keys(t *testing.T) {
	t.Setenv("F13_API_KEY", "")
	t.Setenv("F13_API_KEYS", " first, , second ,")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.F13APIKeys, []string{"first", "second"}) || !cfg.HasF13APIKey() {
		t.Fatal("expected the two F13 keys in configuration order")
	}
	for _, warning := range cfg.Validate() {
		if strings.Contains(warning, "F13_API_KEY") {
			t.Errorf("unexpected warning for list-only configuration: %s", warning)
		}
	}
}

func TestLoadErrorsAndRedaction(t *testing.T) {
	t.Run("invalid port", func(t *testing.T) {
		t.Setenv("PORT", "abc")
		if _, err := Load(); err == nil {
			t.Fatal("expected error for invalid PORT")
		}
	})
	t.Run("invalid asset max bytes", func(t *testing.T) {
		t.Setenv("PORT", "8080")
		t.Setenv("ASSET_MAX_BYTES", "-5")
		if _, err := Load(); err == nil {
			t.Fatal("expected error for invalid ASSET_MAX_BYTES")
		}
	})
	t.Run("log redacts secrets", func(t *testing.T) {
		t.Setenv("PORT", "9090")
		t.Setenv("ASSET_MAX_BYTES", "1024")
		t.Setenv("GEMINI_API_KEY", "super-secret-gemini")
		t.Setenv("TAVILY_API_KEY", "super-secret-tavily")
		t.Setenv("F13_API_KEY", "super-secret-f13")
		t.Setenv("F13_API_KEYS", "super-secret-f13-first,super-secret-f13-second")
		t.Setenv("R2_SECRET_ACCESS_KEY", "super-secret-r2")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		l := slog.New(slog.NewJSONHandler(&b, nil))
		l.Info("loaded", "cfg", cfg)
		out := b.String()
		if strings.Contains(out, "super-secret") {
			t.Fatalf("secret leaked in logs: %s", out)
		}
	})
}
