package config_test

import (
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/internal/config"
)

const juniperPass = "Jp-Hidden-Pass-9921"

func stopSaleEnv(t *testing.T, writes string, drop string) map[string]string {
	t.Helper()
	env := map[string]string{
		"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t),
		"JUNIPER_DM_URL":   "https://dm.example.invalid/webservice/JP/WebService/JP_HotelStopSaleUpdate.asmx",
		"JUNIPER_EMAIL":    "writer@example.invalid",
		"JUNIPER_PASSWORD": juniperPass,
	}
	if writes != "" {
		env["STOP_SALE_WRITES"] = writes
	}
	delete(env, drop)
	return env
}

func TestStopSaleWritesDefaultsFalse(t *testing.T) {
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t)})
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.StopSaleWrites {
		t.Error("StopSaleWrites default = true; want false")
	}
}

func TestStopSaleWritesNeedJuniper(t *testing.T) {
	for _, missing := range []string{"JUNIPER_DM_URL", "JUNIPER_EMAIL", "JUNIPER_PASSWORD"} {
		t.Run(missing, func(t *testing.T) {
			setEnv(t, stopSaleEnv(t, "true", missing))
			_, err := config.Load()
			if err == nil {
				t.Fatal("Load succeeded; want error")
			}
			if !strings.Contains(err.Error(), missing) {
				t.Errorf("error %q does not name %s", err, missing)
			}
			if strings.Contains(err.Error(), juniperPass) {
				t.Errorf("error leaks the password: %q", err)
			}
		})
	}
}

func TestStopSaleWritesWithJuniper(t *testing.T) {
	setEnv(t, stopSaleEnv(t, "true", ""))
	c, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.StopSaleWrites || c.JuniperDMURL == "" || c.JuniperEmail != "writer@example.invalid" || c.JuniperPass != juniperPass {
		t.Errorf("Load = writes %v url %q email %q; want all set", c.StopSaleWrites, c.JuniperDMURL, c.JuniperEmail)
	}
}

func TestStopSaleWritesOffJuniperOptional(t *testing.T) {
	for _, writes := range []string{"", "false"} {
		for _, missing := range []string{"JUNIPER_DM_URL", "JUNIPER_EMAIL", "JUNIPER_PASSWORD"} {
			setEnv(t, stopSaleEnv(t, writes, missing))
			if _, err := config.Load(); err != nil {
				t.Errorf("STOP_SALE_WRITES=%q without %s: Load: %v", writes, missing, err)
			}
		}
	}
	setEnv(t, map[string]string{"DATABASE_URL": "postgres://x", "SECRETS_KEY": validKey(t), "STOP_SALE_WRITES": "false"})
	if _, err := config.Load(); err != nil {
		t.Errorf("STOP_SALE_WRITES=false with no Juniper vars: Load: %v", err)
	}
}
