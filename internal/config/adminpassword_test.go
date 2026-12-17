package config_test

import (
	"os"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/config"
)

// setAdmin sets ADMIN_PASSWORD, or unsets it when v is nil.
func setAdmin(t *testing.T, v *string) {
	t.Helper()
	t.Setenv("ADMIN_PASSWORD", "") // registers restore
	if v == nil {
		if err := os.Unsetenv("ADMIN_PASSWORD"); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv("ADMIN_PASSWORD", *v)
}

func TestAdminPasswordOptional(t *testing.T) {
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
	setHub(t, nil)
	setAdmin(t, nil)
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load without ADMIN_PASSWORD: %v", err)
	}
	if c.AdminPassword != "" {
		t.Errorf("AdminPassword = %q; want empty (interface off)", c.AdminPassword)
	}
}

func TestAdminPasswordLength(t *testing.T) {
	for _, tc := range []struct {
		v  string
		ok bool
	}{
		{"x", false},
		{"elevenchars", false}, // 11
		{"twelve-chars", true}, // 12
		{"a much longer admin password", true},
	} {
		t.Run(tc.v, func(t *testing.T) {
			setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
			setHub(t, nil)
			v := tc.v
			setAdmin(t, &v)
			c, err := config.Load()
			if !tc.ok {
				if err == nil {
					t.Fatal("Load accepted a short ADMIN_PASSWORD")
				}
				if strings.Contains(err.Error(), tc.v) {
					t.Errorf("error quotes the password: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.AdminPassword != tc.v {
				t.Errorf("AdminPassword = %q", c.AdminPassword)
			}
		})
	}
}
