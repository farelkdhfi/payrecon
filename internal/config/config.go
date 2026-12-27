// Package config reads application settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/farelkdhfi/payrecon/internal/logging"
)

// Config holds every setting the application needs.
type Config struct {
	HTTPAddr        string
	DatabaseURL     logging.Secret
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	MayarBaseURL    string
	MayarAPIKey     logging.Secret
	WebhookToken    logging.Secret
	SigningKey      logging.Secret
}

// Mayar's production host. The sandbox is api.mayar.io.
const productionMayarHost = "api.mayar.id"

const minSecretLength = 32

// Load reads settings through getenv, which is os.Getenv outside of tests.
// It reports every invalid setting at once.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		HTTPAddr:        ":8080",
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 15 * time.Second,
		MayarBaseURL:    "https://api.mayar.io",
		MayarAPIKey:     logging.Secret(getenv("MAYAR_API_KEY")),
		WebhookToken:    logging.Secret(getenv("MAYAR_WEBHOOK_TOKEN")),
		SigningKey:      logging.Secret(getenv("CALLBACK_SIGNING_KEY")),
	}
	var errs []error

	if v := getenv("HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	}

	cfg.DatabaseURL = logging.Secret(getenv("DATABASE_URL"))
	if cfg.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	if v := getenv("LOG_LEVEL"); v != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
		}
	}

	if v := getenv("SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err))
		case d <= 0:
			errs = append(errs, errors.New("SHUTDOWN_TIMEOUT must be positive"))
		default:
			cfg.ShutdownTimeout = d
		}
	}

	if v := getenv("MAYAR_BASE_URL"); v != "" {
		cfg.MayarBaseURL = v
	}
	if err := checkMayarURL(cfg.MayarBaseURL, getenv("MAYAR_ALLOW_PRODUCTION") == "true"); err != nil {
		errs = append(errs, fmt.Errorf("MAYAR_BASE_URL: %w", err))
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ValidateServe checks the settings that only the serve command needs.
func (c Config) ValidateServe() error {
	var errs []error
	if c.MayarAPIKey == "" {
		errs = append(errs, errors.New("MAYAR_API_KEY is required"))
	}
	if len(c.WebhookToken) < minSecretLength {
		errs = append(errs, fmt.Errorf("MAYAR_WEBHOOK_TOKEN needs at least %d characters", minSecretLength))
	}
	return errors.Join(append(errs, c.ValidateSigningKey())...)
}

// ValidateSigningKey checks the key that client signing secrets come from.
func (c Config) ValidateSigningKey() error {
	if len(c.SigningKey) < minSecretLength {
		return fmt.Errorf("CALLBACK_SIGNING_KEY needs at least %d characters", minSecretLength)
	}
	return nil
}

// checkMayarURL blocks real payments unless they are allowed explicitly.
func checkMayarURL(raw string, allowProduction bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("must be an http or https URL")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == productionMayarHost && !allowProduction {
		return errors.New("points to production, which needs MAYAR_ALLOW_PRODUCTION=true")
	}
	return nil
}
