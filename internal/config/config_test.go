package config_test

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/config"
	"github.com/arabiabeds/channel-manager/internal/secrets"
)

var vars = []string{"DATABASE_URL", "SECRETS_KEY", "HTTP_ADDR", "MIGRATE_ON_START", "KWENTRA_BASE_URL",
	"STOP_SALE_WRITES", "JUNIPER_DM_URL", "JUNIPER_EMAIL", "JUNIPER_PASSWORD"}

// setEnv sets every config var: a value from env, or unset if absent.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range vars {
		t.Setenv(k, "") // registers restore
		if v, ok := env[k]; ok {
			t.Setenv(k, v)
		} else if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

func validKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestLoadDefaults(t *testing.T) {
	key := validKey(t)
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://u:p@h/db", "SECRETS_KEY": key})
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.DatabaseURL != "postgres://u:p@h/db" || c.SecretsKey != key {
		t.Fatalf("Load = %+v", c)
	}
	if c.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q; want :8080", c.HTTPAddr)
	}
	if c.MigrateOnStart {
		t.Error("MigrateOnStart default = true; want false")
	}
}

func TestLoadOverrides(t *testing.T) {
	setEnv(t, map[string]string{
		"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t),
		"HTTP_ADDR": "127.0.0.1:9999", "MIGRATE_ON_START": "true",
	})
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.HTTPAddr != "127.0.0.1:9999" || !c.MigrateOnStart {
		t.Fatalf("Load = %+v", c)
	}
}

func TestLoadErrors(t *testing.T) {
	good := validKey(t)
	short := base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key"))
	tests := []struct {
		name     string
		env      map[string]string
		mention  string // the error should name this variable
		mustHide string // the error must not contain this value
	}{
		{"missing DATABASE_URL", map[string]string{"SECRETS_KEY": good}, "DATABASE_URL", good},
		{"missing SECRETS_KEY", map[string]string{"DATABASE_URL": "postgres://x"}, "SECRETS_KEY", ""},
		{"empty SECRETS_KEY", map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": ""}, "SECRETS_KEY", ""},
		{"short SECRETS_KEY", map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": short}, "SECRETS_KEY", short},
		{"garbage SECRETS_KEY", map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": "my-plain-password-123"}, "SECRETS_KEY", "my-plain-password-123"},
		{"bad MIGRATE_ON_START", map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": good, "MIGRATE_ON_START": "maybe"}, "MIGRATE_ON_START", good},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)
			_, err := config.Load()
			if err == nil {
				t.Fatal("Load succeeded; want error")
			}
			if !strings.Contains(err.Error(), tc.mention) {
				t.Errorf("error %q does not name %s", err, tc.mention)
			}
			if tc.mustHide != "" && strings.Contains(err.Error(), tc.mustHide) {
				t.Errorf("error leaks secret value: %q", err)
			}
		})
	}
}

func TestLoadBadKeyIsErrInvalidKey(t *testing.T) {
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": "AAAA"})
	_, err := config.Load()
	if !errors.Is(err, secrets.ErrInvalidKey) {
		t.Fatalf("Load err = %v; want wrapping secrets.ErrInvalidKey", err)
	}
}
