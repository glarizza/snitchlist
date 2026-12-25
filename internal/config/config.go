// Package config loads and validates environment configuration.
package config

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime configuration, loaded from environment variables.
type Config struct {
	SeerrURL      string
	SeerrAPIKey   string
	AppURL        string
	DataDir       string
	ListenAddr    string
	TZ            string
	SyncInterval  time.Duration
	DataStartDate time.Time // zero means "all history" (D18)
	HasStartDate  bool
	LogLevel      string
	LogDir        string // empty = file sink disabled (spec 20261215)
	// HasSeerr / HasTautulli: complete source pairs (spec 20261214 WS2).
	HasSeerr    bool
	HasTautulli bool
	// Admin declaration is Plex-anchored (spec 20261214 WS1): usernames are
	// matched case-insensitively; ids are the exact fallback.
	AdminPlexUsernames []string
	AdminPlexIDs       []int64
	OptedOutCanPlay    bool
	// RequireApproval parks newly-synced users until an admin approves
	// them (D20, default off).
	RequireApproval bool
	// TrustProxyHeaders makes per-IP rate limits trust CF-Connecting-IP /
	// X-Forwarded-For (deploy behind the Cloudflare tunnel; leave off when
	// directly exposed).
	TrustProxyHeaders bool
	// TrustedProxies restricts WHICH TCP peers may supply proxy headers
	// (CF-Connecting-IP / X-Forwarded-For / X-Forwarded-Proto). Empty means
	// no peer is trusted: even with TrustProxyHeaders on, headers are
	// ignored and the socket peer is the client IP (hardening design C2).
	TrustedProxies []netip.Prefix
	// AccessLogExcludeProbes skips access-log lines whose TCP peer is
	// loopback — structurally self-probe traffic (the container's own
	// healthcheck dials loopback; no external caller can originate from
	// it). Opt-in; default off = every request logged. Access-log only:
	// limiters and security events still see every request.
	AccessLogExcludeProbes bool
	MinDecoys              int
	RoundOptions           int // options per round (answer + decoys); default 6
	GuessesPerRound        int // attempts before the answer is revealed; default 2 (watch game)
	RoundQuestions         int // main questions per round; default 5 (round recap)
	// Watch data (optional; design doc §18.2).
	TautulliURL string
	TautulliKey string
}

// parseTrustedProxies splits a comma-separated list of IPs or CIDRs. Bare
// addresses expand to host routes (/32 for v4, /128 for v6).
func parseTrustedProxies(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var p netip.Prefix
		if strings.Contains(part, "/") {
			var err error
			p, err = netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES %q is not a valid IP or CIDR: %w", part, err)
			}
		} else {
			addr, err := netip.ParseAddr(part)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES %q is not a valid IP or CIDR: %w", part, err)
			}
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			p = netip.PrefixFrom(addr, bits)
		}
		out = append(out, p)
	}
	return out, nil
}

// Load reads configuration from the process environment and validates it.
// Missing or malformed required values return an error; callers must exit.
func Load() (Config, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	var c Config
	var errs []string

	c.SeerrURL = strings.TrimSpace(getenv("SEERR_URL"))
	c.SeerrAPIKey = strings.TrimSpace(getenv("SEERR_API_KEY"))

	c.AppURL = strings.TrimSpace(getenv("APP_URL"))
	c.DataDir = getenv("DATA_DIR")
	if c.DataDir == "" {
		c.DataDir = "/data"
	}
	c.ListenAddr = getenv("LISTEN_ADDR")
	if c.ListenAddr == "" {
		c.ListenAddr = ":8080"
	}
	c.TZ = getenv("TZ")
	if c.TZ == "" {
		c.TZ = "America/Los_Angeles"
	}

	c.SyncInterval = 15 * time.Minute
	if v := strings.TrimSpace(getenv("SYNC_INTERVAL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Sprintf("SYNC_INTERVAL %q is not a valid positive duration", v))
		} else {
			c.SyncInterval = d
		}
	}

	if v := strings.TrimSpace(getenv("DATA_START_DATE")); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("DATA_START_DATE %q is not YYYY-MM-DD", v))
		} else {
			c.DataStartDate = t
			c.HasStartDate = true
		}
	}

	c.LogLevel = getenv("LOG_LEVEL")
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	c.LogDir = strings.TrimSpace(getenv("LOG_DIR"))

	if v := strings.TrimSpace(getenv("ADMIN_PLEX_USERNAMES")); v != "" {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				c.AdminPlexUsernames = append(c.AdminPlexUsernames, part)
			}
		}
	}
	if v := strings.TrimSpace(getenv("ADMIN_PLEX_IDS")); v != "" {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			n, err := strconv.ParseInt(part, 10, 64)
			if err != nil {
				errs = append(errs, fmt.Sprintf("ADMIN_PLEX_IDS contains non-integer %q", part))
				continue
			}
			c.AdminPlexIDs = append(c.AdminPlexIDs, n)
		}
	}

	c.OptedOutCanPlay = true
	if v := strings.TrimSpace(getenv("OPTED_OUT_CAN_PLAY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("OPTED_OUT_CAN_PLAY %q is not a boolean", v))
		} else {
			c.OptedOutCanPlay = b
		}
	}
	for _, env := range []struct {
		key string
		dst *bool
	}{{"REQUIRE_ADMIN_APPROVAL", &c.RequireApproval},
		{"TRUST_PROXY_HEADERS", &c.TrustProxyHeaders},
		{"ACCESS_LOG_EXCLUDE_PROBES", &c.AccessLogExcludeProbes}} {
		if v := strings.TrimSpace(getenv(env.key)); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s %q is not a boolean", env.key, v))
			} else {
				*env.dst = b
			}
		}
	}

	if v := strings.TrimSpace(getenv("TRUSTED_PROXIES")); v != "" {
		prefixes, err := parseTrustedProxies(v)
		if err != nil {
			errs = append(errs, err.Error())
		} else {
			c.TrustedProxies = prefixes
		}
	}

	c.MinDecoys = 1
	if v := strings.TrimSpace(getenv("MIN_DECOYS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			errs = append(errs, fmt.Sprintf("MIN_DECOYS %q is not a non-negative integer", v))
		} else {
			c.MinDecoys = n
		}
	}

	c.RoundOptions = 6
	if v := strings.TrimSpace(getenv("ROUND_OPTIONS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 4 {
			errs = append(errs, fmt.Sprintf("ROUND_OPTIONS %q is not an integer >= 4", v))
		} else {
			c.RoundOptions = n
		}
	}

	c.GuessesPerRound = 2
	if v := strings.TrimSpace(getenv("GUESSES_PER_ROUND")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Sprintf("GUESSES_PER_ROUND %q is not an integer >= 1", v))
		} else {
			c.GuessesPerRound = n
		}
	}

	c.RoundQuestions = 5
	if v := strings.TrimSpace(getenv("ROUND_QUESTIONS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 3 || n > 30 {
			errs = append(errs, fmt.Sprintf("ROUND_QUESTIONS %q is not an integer in 3..30", v))
		} else {
			c.RoundQuestions = n
		}
	}

	c.TautulliURL = strings.TrimSpace(getenv("TAUTULLI_URL"))
	c.TautulliKey = strings.TrimSpace(getenv("TAUTULLI_API_KEY"))
	// One without the other is ignored (watch sync just stays off), but a
	// half-configured pair is almost certainly a typo — warn via error only
	// if both are empty-but-present... keep it simple: require nothing here;
	// watchsync.Configured gates the feature.

	// Source flexibility (spec 20261214 WS2): the game runs on Seerr alone
	// (request questions), Tautulli alone (watch questions), or both. At
	// least one complete pair is required; a half-configured Seerr pair is
	// a typo and stays an error.
	c.HasSeerr = c.SeerrURL != "" && c.SeerrAPIKey != ""
	c.HasTautulli = c.TautulliURL != "" && c.TautulliKey != ""
	if (c.SeerrURL == "") != (c.SeerrAPIKey == "") {
		errs = append(errs, "SEERR_URL and SEERR_API_KEY must be set together")
	}
	if !c.HasSeerr && !c.HasTautulli {
		errs = append(errs, "at least one source is required: set both SEERR_URL+SEERR_API_KEY and/or both TAUTULLI_URL+TAUTULLI_API_KEY")
	}

	if len(errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return c, nil
}
