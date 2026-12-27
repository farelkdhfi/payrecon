package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/farelkdhfi/payrecon/internal/logging"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DATABASE_URL": "postgres://db"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		HTTPAddr:        ":8080",
		DatabaseURL:     "postgres://db",
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 15 * time.Second,
		MayarBaseURL:    "https://api.mayar.io",
	}
	if cfg != want {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"DATABASE_URL":     "postgres://db",
		"HTTP_ADDR":        "127.0.0.1:9000",
		"LOG_LEVEL":        "debug",
		"SHUTDOWN_TIMEOUT": "3s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != "127.0.0.1:9000" || cfg.LogLevel != slog.LevelDebug || cfg.ShutdownTimeout != 3*time.Second {
		t.Errorf("overrides were not applied: %+v", cfg)
	}
}

func TestLoadReportsEveryInvalidSetting(t *testing.T) {
	_, err := Load(env(map[string]string{"LOG_LEVEL": "loud", "SHUTDOWN_TIMEOUT": "-1s"}))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, name := range []string{"DATABASE_URL", "LOG_LEVEL", "SHUTDOWN_TIMEOUT"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestProductionMayarNeedsPermission(t *testing.T) {
	values := map[string]string{"DATABASE_URL": "postgres://db", "MAYAR_BASE_URL": "https://API.mayar.id/"}
	if _, err := Load(env(values)); err == nil {
		t.Error("production was accepted without permission")
	}
	values["MAYAR_ALLOW_PRODUCTION"] = "true"
	if _, err := Load(env(values)); err != nil {
		t.Errorf("production was refused with permission: %v", err)
	}
}

func TestValidateServe(t *testing.T) {
	err := Config{WebhookToken: "short"}.ValidateServe()
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, name := range []string{"MAYAR_API_KEY", "MAYAR_WEBHOOK_TOKEN", "CALLBACK_SIGNING_KEY"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
	secret := logging.Secret(strings.Repeat("x", 32))
	ok := Config{MayarAPIKey: "key", WebhookToken: secret, SigningKey: secret}
	if err := ok.ValidateServe(); err != nil {
		t.Error(err)
	}
}
