package config

import (
	"strings"
	"testing"
	"time"
)

func fullEnv() map[string]string {
	return map[string]string{
		"SEERR_URL":     "http://seerr:5055",
		"SEERR_API_KEY": "k",
	}
}

func getenvFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadRequired(t *testing.T) {
	for _, missing := range []string{"SEERR_URL", "SEERR_API_KEY"} {
		env := fullEnv()
		delete(env, missing)
		_, err := load(getenvFrom(env))
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("missing %s: want error naming it, got %v", missing, err)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(getenvFrom(fullEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != "/data" {
		t.Errorf("DataDir default = %q", c.DataDir)
	}
	if c.ListenAddr != ":8080" {
		t.Errorf("ListenAddr default = %q", c.ListenAddr)
	}
	if c.TZ != "America/Los_Angeles" {
		t.Errorf("TZ default = %q", c.TZ)
	}
	if c.SyncInterval != 15*time.Minute {
		t.Errorf("SyncInterval default = %v", c.SyncInterval)
	}
	if c.HasStartDate {
		t.Error("HasStartDate should be false when DATA_START_DATE unset")
	}
	if c.LogLevel != "info" {
		t.Errorf("LogLevel default = %q", c.LogLevel)
	}
	if !c.OptedOutCanPlay {
		t.Error("OptedOutCanPlay default should be true")
	}
	if c.MinDecoys != 1 {
		t.Errorf("MinDecoys default = %d", c.MinDecoys)
	}
}

func TestLoadValid(t *testing.T) {
	env := fullEnv()
	env["DATA_START_DATE"] = "2026-01-01"
	env["SYNC_INTERVAL"] = "5m"
	env["ADMIN_SEERR_IDS"] = "1, 3"
	c, err := load(getenvFrom(env))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if !c.HasStartDate || !c.DataStartDate.Equal(want) {
		t.Errorf("DataStartDate = %v (has=%v)", c.DataStartDate, c.HasStartDate)
	}
	if c.SyncInterval != 5*time.Minute {
		t.Errorf("SyncInterval = %v", c.SyncInterval)
	}
	if len(c.AdminSeerrIDs) != 2 || c.AdminSeerrIDs[0] != 1 || c.AdminSeerrIDs[1] != 3 {
		t.Errorf("AdminSeerrIDs = %v", c.AdminSeerrIDs)
	}
}

func TestLoadInvalid(t *testing.T) {
	cases := map[string][2]string{
		"SYNC_INTERVAL":      {"notaduration", "SYNC_INTERVAL"},
		"DATA_START_DATE":    {"yesterday", "DATA_START_DATE"},
		"ADMIN_SEERR_IDS":    {"1,abc", "ADMIN_SEERR_IDS"},
		"OPTED_OUT_CAN_PLAY": {"maybe", "OPTED_OUT_CAN_PLAY"},
		"MIN_DECOYS":         {"-1", "MIN_DECOYS"},
	}
	for name, tc := range cases {
		env := fullEnv()
		env[name] = tc[0]
		_, err := load(getenvFrom(env))
		if err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%s=%q: want error naming %s, got %v", name, tc[0], tc[1], err)
		}
	}
}

func TestLoadUsesOsEnv(t *testing.T) {
	t.Setenv("SEERR_URL", "http://x")
	t.Setenv("SEERR_API_KEY", "y")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestRoundOptions(t *testing.T) {
	c, err := load(getenvFrom(fullEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.RoundOptions != 6 {
		t.Errorf("RoundOptions default = %d, want 6", c.RoundOptions)
	}
	env := fullEnv()
	env["ROUND_OPTIONS"] = "8"
	c, err = load(getenvFrom(env))
	if err != nil || c.RoundOptions != 8 {
		t.Errorf("ROUND_OPTIONS=8: %d %v", c.RoundOptions, err)
	}
	env["ROUND_OPTIONS"] = "3" // below the >= 4 floor
	if _, err := load(getenvFrom(env)); err == nil {
		t.Error("ROUND_OPTIONS=3 should be rejected")
	}
}

func TestRoundFilter(t *testing.T) {
	c, err := load(getenvFrom(fullEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.RoundFilter != "any" {
		t.Errorf("RoundFilter default = %q", c.RoundFilter)
	}
	for _, ok := range []string{"watched", "unwatched"} {
		env := fullEnv()
		env["ROUND_FILTER"] = ok
		if _, err := load(getenvFrom(env)); err != nil {
			t.Errorf("ROUND_FILTER=%s rejected: %v", ok, err)
		}
	}
	env := fullEnv()
	env["ROUND_FILTER"] = "popular"
	if _, err := load(getenvFrom(env)); err == nil {
		t.Error("ROUND_FILTER=popular should be rejected")
	}
}

func TestAccessEnvParsing(t *testing.T) {
	env := fullEnv()
	env["REQUIRE_ADMIN_APPROVAL"] = "true"
	env["TRUST_PROXY_HEADERS"] = "1"
	c, err := load(getenvFrom(env))
	if err != nil {
		t.Fatal(err)
	}
	if !c.RequireApproval || !c.TrustProxyHeaders {
		t.Errorf("RequireApproval=%v TrustProxyHeaders=%v", c.RequireApproval, c.TrustProxyHeaders)
	}
	// Defaults are off.
	c, err = load(getenvFrom(fullEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.RequireApproval || c.TrustProxyHeaders {
		t.Error("access flags default on")
	}
	// Bad bool is rejected.
	env = fullEnv()
	env["REQUIRE_ADMIN_APPROVAL"] = "maybe"
	if _, err := load(getenvFrom(env)); err == nil || !strings.Contains(err.Error(), "REQUIRE_ADMIN_APPROVAL") {
		t.Errorf("bad bool: %v", err)
	}
}
