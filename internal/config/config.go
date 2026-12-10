// Package config loads the service configuration from the environment.
package config

import (
	"fmt"

	"github.com/kelseyhightower/envconfig"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
	"github.com/arabiabeds/channel-manager/internal/secrets"
)

// Config is the full configuration of `serve`.
type Config struct {
	DatabaseURL    string `envconfig:"DATABASE_URL" required:"true"`
	SecretsKey     string `envconfig:"SECRETS_KEY" required:"true"`
	HTTPAddr       string `envconfig:"HTTP_ADDR" default:":8080"`
	MigrateOnStart bool   `envconfig:"MIGRATE_ON_START" default:"false"`
	KwentraBaseURL string `envconfig:"KWENTRA_BASE_URL" `
}

// Load reads the environment and validates SECRETS_KEY. Errors never contain
// the key value.
func Load() (Config, error) {
	var c Config
	if err := envconfig.Process("", &c); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if c.KwentraBaseURL == "" {
		c.KwentraBaseURL = kwentra.ProdBaseURL
	}
	if _, err := secrets.New(c.SecretsKey); err != nil {
		return Config{}, fmt.Errorf("config: SECRETS_KEY: %w", err)
	}
	return c, nil
}
