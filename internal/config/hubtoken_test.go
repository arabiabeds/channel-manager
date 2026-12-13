package config_test

import (
	"os"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/config"
)

// setHub sets HUB_TOKEN, or unsets it when v is nil.
func setHub(t *testing.T, v *string) {
	t.Helper()
	t.Setenv("HUB_TOKEN", "") // registers restore
	if v == nil {
		if err := os.Unsetenv("HUB_TOKEN"); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv("HUB_TOKEN", *v)
}

func TestHubTokenOptional(t *testing.T) {
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
	setHub(t, nil)
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load without HUB_TOKEN: %v", err)
	}
	if c.HubToken != "" {
		t.Errorf("HubToken = %q; want empty", c.HubToken)
	}
}

func TestHubTokenTooShort(t *testing.T) {
	for _, v := range []string{"x", "short-Tok-15chr"} { // 1 and 15 characters
		t.Run(v, func(t *testing.T) {
			setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
			setHub(t, &v)
			_, err := config.Load()
			if err == nil {
				t.Fatal("Load succeeded with a short HUB_TOKEN; want error")
			}
			if strings.Contains(err.Error(), v) {
				t.Errorf("error leaks the token: %q", err)
			}
		})
	}
}

func TestHubTokenAccepted(t *testing.T) {
	for _, v := range []string{"exactly-16-chars", "a-much-longer-hub-token-value-0123456789"} {
		t.Run(v, func(t *testing.T) {
			setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
			setHub(t, &v)
			c, err := config.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.HubToken != v {
				t.Errorf("HubToken = %q; want %q", c.HubToken, v)
			}
		})
	}
}
