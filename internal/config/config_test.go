package config

import (
	"net/netip"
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
	env["ADMIN_PLEX_USERNAMES"] = "Robin, Sam"
	env["ADMIN_PLEX_IDS"] = "1, 3"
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
	if len(c.AdminPlexUsernames) != 2 || c.AdminPlexUsernames[0] != "Robin" || c.AdminPlexUsernames[1] != "Sam" {
		t.Errorf("AdminPlexUsernames = %v", c.AdminPlexUsernames)
	}
	if len(c.AdminPlexIDs) != 2 || c.AdminPlexIDs[0] != 1 || c.AdminPlexIDs[1] != 3 {
		t.Errorf("AdminPlexIDs = %v", c.AdminPlexIDs)
	}
}

func TestLoadInvalid(t *testing.T) {
	cases := map[string][2]string{
		"SYNC_INTERVAL":      {"notaduration", "SYNC_INTERVAL"},
		"DATA_START_DATE":    {"yesterday", "DATA_START_DATE"},
		"ADMIN_PLEX_IDS":     {"1,abc", "ADMIN_PLEX_IDS"},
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

// Source flexibility (spec 20261214 WS2): Seerr alone, Tautulli alone, or
// both; zero sources is a boot error; a half Seerr pair is a typo.
func TestLoadSourceFlexibility(t *testing.T) {
	env := map[string]string{}
	if _, err := load(getenvFrom(env)); err == nil ||
		!strings.Contains(err.Error(), "at least one source") {
		t.Errorf("zero sources err = %v", err)
	}
	env["TAUTULLI_URL"] = "http://tautulli:8181"
	if _, err := load(getenvFrom(env)); err == nil ||
		!strings.Contains(err.Error(), "at least one source") {
		t.Errorf("half tautulli err = %v", err)
	}
	env["TAUTULLI_API_KEY"] = "k"
	c, err := load(getenvFrom(env))
	if err != nil {
		t.Fatalf("tautulli-only: %v", err)
	}
	if !c.HasTautulli || c.HasSeerr {
		t.Errorf("hasSeerr/hasTautulli = %v/%v", c.HasSeerr, c.HasTautulli)
	}
	env2 := map[string]string{"SEERR_URL": "http://seerr:5055"}
	if _, err := load(getenvFrom(env2)); err == nil ||
		!strings.Contains(err.Error(), "must be set together") {
		t.Errorf("half seerr err = %v", err)
	}
}

func TestParseTrustedProxies(t *testing.T) {
	got, err := parseTrustedProxies("10.0.0.1, 172.16.0.0/12 ,fd00::1")
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.1/32"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("fd00::1/128"),
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %v, want %v", i, got[i], want[i])
		}
	}
	if got, err := parseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Errorf("empty = %v, %v", got, err)
	}
	for _, bad := range []string{"garbage", "10.0.0.1/33", "10.0.0.256"} {
		if _, err := parseTrustedProxies(bad); err == nil {
			t.Errorf("%q parsed without error", bad)
		}
	}
}
