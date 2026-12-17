// Package config loads the service configuration from the environment.
package config

import (
	"errors"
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

	HubToken string `envconfig:"HUB_TOKEN"`

	AdminPassword string `envconfig:"ADMIN_PASSWORD"`

	StopSaleWrites bool   `envconfig:"STOP_SALE_WRITES" default:"false"`
	JuniperDMURL   string `envconfig:"JUNIPER_DM_URL"`
	JuniperEmail   string `envconfig:"JUNIPER_EMAIL"`
	JuniperPass    string `envconfig:"JUNIPER_PASSWORD"`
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
	if c.HubToken != "" && len(c.HubToken) < 16 {
		return Config{}, errors.New("config: HUB_TOKEN must be at least 16 characters")
	}
	if c.AdminPassword != "" && len(c.AdminPassword) < 12 {
		return Config{}, errors.New("config: ADMIN_PASSWORD must be at least 12 characters")
	}
	if c.StopSaleWrites {
		for _, v := range []struct{ name, val string }{{"JUNIPER_DM_URL", c.JuniperDMURL}, {"JUNIPER_EMAIL", c.JuniperEmail}, {"JUNIPER_PASSWORD", c.JuniperPass}} {
			if v.val == "" {
				return Config{}, fmt.Errorf("config: %s is required when STOP_SALE_WRITES is true", v.name)
			}
		}
	}
	return c, nil
}
