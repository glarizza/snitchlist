package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/glarizza/snitchlist/internal/game"
	"github.com/glarizza/snitchlist/internal/plexauth"
	"github.com/glarizza/snitchlist/internal/privacy"
	"github.com/glarizza/snitchlist/internal/seerr"
	"github.com/glarizza/snitchlist/internal/store"
	"github.com/glarizza/snitchlist/internal/version"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

const pinTimeout = 5 * time.Minute

// App wires the web layer.
type App struct {
	DB       *sql.DB
	Sessions *Sessions
	Plex     plexauth.Service
	Game     *game.Game
	Privacy  *privacy.Service
	// Seerr is used for on-demand metadata fetches (e.g. About synopsis).
	// Optional; nil disables live fetch fallback.
	Seerr  *seerr.Client
	AppURL string
	Log    *slog.Logger
	Tmpl   *template.Template
	// RunSync triggers an immediate Seerr sync (admin "sync now"); nil
	// disables the button's action.
	RunSync func()
	// Admin policy (design doc §11; Plex-anchored per spec 20261214 WS1).
	AdminPlexUsernames []string
	AdminPlexIDs       []int64
	// SeerrConfigured is false on single-source (Tautulli-only) installs:
	// login then anchors identities locally, gated by admin approval.
	SeerrConfigured bool
	// WatchConfigured mirrors config.HasTautulli for source-aware guidance
	// copy when the question pool is empty (spec 20261214 WS2).
	WatchConfigured bool
	OptedOutCanPlay bool
	// RequireApproval parks newly-synced users until an admin approves
	// them (D20, default off).
	RequireApproval bool
	// TrustProxyHeaders makes client-IP rate limits read
	// CF-Connecting-IP / X-Forwarded-For (deploy behind Cloudflare tunnel;
	// off when the app is directly exposed).
	TrustProxyHeaders bool
	// TrustedProxies limits which TCP peers may supply proxy headers
	// (hardening design C2); empty = trust none.
	TrustedProxies []netip.Prefix
	// AccessLogger receives the per-request access log line (hardening
	// design C5); nil falls back to Log so no request trail is lost.
	AccessLogger *slog.Logger
	// AccessLogExcludeProbes skips access-log lines for loopback-peer
	// requests (the container's own healthcheck probe); opt-in.
	AccessLogExcludeProbes bool
	// AuthLimiter and GlobalLimiter are per-IP blunt-force protection
	// (§18.6). Nil disables.
	AuthLimiter   *IPLimiter
	GlobalLimiter *IPLimiter

	clientID     string
	pinCreatedAt sync.Map // pinID → time.Time

	roundLimiter *rateLimiter
	guessLimiter *rateLimiter
}

// NewApp parses templates and loads (or creates) the stable Plex client ID.
func NewApp(db *sql.DB, plex plexauth.Service, appURL string, log *slog.Logger) (*App, error) {
	tmpl, err := template.New("snitchlist").Funcs(template.FuncMap{
		"add":       func(a, b int) int { return a + b },
		"joinNames": joinNames,
		// appVersion renders the build identity line in the footer/settings
		// (design doc ai-specs/20261212-snitchlist-versioning.md §2.4).
		"appVersion": version.Footer,
	}).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	clientID, err := store.GetSetting(db, "plex_client_id")
	if err != nil {
		return nil, err
	}
	if clientID == "" {
		clientID, err = randomHex(16)
		if err != nil {
			return nil, err
		}
		if err := store.SetSetting(db, "plex_client_id", clientID); err != nil {
			return nil, err
		}
	}
	return &App{
		DB:       db,
		Sessions: &Sessions{DB: db},
		Plex:     plex,
		Game:     &game.Game{DB: db},
		AppURL:   appURL,
		Log:      log,
		Tmpl:     tmpl,
		clientID: clientID,

		roundLimiter: newRateLimiter(30, time.Minute),
		guessLimiter: newRateLimiter(60, time.Minute),
	}, nil
}

// Routes returns the mux with session + CSRF middleware applied.
func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", Healthz(a.DB))
	mux.HandleFunc("GET /favicon.ico", a.handleFavicon)
	mux.HandleFunc("GET /apple-touch-icon.png", a.handleAppleTouchIcon)
	mux.HandleFunc("GET /apple-touch-icon-precomposed.png", a.handleAppleTouchIcon)
	mux.HandleFunc("GET /", a.handleIndex)
	mux.HandleFunc("GET /auth/plex/start", a.limitIP(a.AuthLimiter, a.handlePlexStart))
	mux.HandleFunc("GET /auth/callback", a.limitIP(a.AuthLimiter, a.handlePlexCallback))
	mux.HandleFunc("POST /auth/logout", a.handleLogout)
	mux.HandleFunc("GET /play", a.requireSession(a.handlePlay))
	mux.HandleFunc("POST /round/start", a.requireSession(a.handleRoundStart))
	mux.HandleFunc("POST /round/custom", a.requireSession(a.handleCustomRoundStart))
	mux.HandleFunc("POST /round/classic", a.requireSession(a.handleClassicRoundStart))
	mux.HandleFunc("GET /achievements", a.requireSession(a.handleAchievements))
	mux.HandleFunc("POST /round", a.requireSession(a.handleRound))
	mux.HandleFunc("GET /notice", a.requireSession(a.handleNotice))
	mux.HandleFunc("POST /notice/ack", a.requireSession(a.handleNoticeAck))
	mux.HandleFunc("POST /notice/optout", a.requireSession(a.handleNoticeOptOut))
	mux.HandleFunc("GET /leaderboard", a.requireSession(a.handleLeaderboard))
	mux.HandleFunc("GET /settings", a.requireSession(a.handleSettings))
	mux.HandleFunc("POST /settings", a.requireSession(a.handleSettingsPost))
	mux.HandleFunc("GET /me/requests", a.requireSession(a.handleMyRequests))
	mux.HandleFunc("POST /me/requests/hide", a.requireSession(a.handleHideMedia))
	mux.HandleFunc("POST /me/requests/unhide", a.requireSession(a.handleUnhideMedia))
	mux.HandleFunc("GET /me/export", a.requireSession(a.handleExport))
	mux.HandleFunc("POST /me/delete", a.requireSession(a.handleDeleteData))
	mux.HandleFunc("GET /admin", a.requireSession(a.handleAdmin))
	mux.HandleFunc("POST /admin", a.requireSession(a.handleAdminPost))
	mux.HandleFunc("GET /admin/export-preferences", a.requireSession(a.handleExportPreferences))
	mux.HandleFunc("POST /admin/import-preferences", a.requireSession(a.handleImportPreferences))
	mux.HandleFunc("POST /round/{id}/hint", a.requireSession(a.handleHint))
	mux.HandleFunc("POST /round/{id}/hint/same", a.requireSession(a.handleSameHint))
	mux.HandleFunc("POST /round/{id}/about", a.requireSession(a.handleAbout))
	mux.HandleFunc("POST /round/{id}/guess", a.requireSession(a.handleGuess))
	mux.Handle("GET /static/", a.staticHandler())
	// Middleware order (outermost first): logging → security headers →
	// https enforcement → global IP limit → session/CSRF → panic recovery →
	// routes.
	var handler http.Handler = a.withSession(recoverer(a.Log, mux))
	if a.GlobalLimiter != nil {
		handler = a.limitIP(a.GlobalLimiter, handler.ServeHTTP)
	}
	return logging(a,
		securityHeaders(
			a.httpsRedirect(handler)))
}

// ClientID exposes the stable Plex client identifier for the plexauth service.
func (a *App) ClientID() string { return a.clientID }

func recoverer(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				log.Error("panic recovered", "error", err, "path", r.URL.Path,
					"req_id", reqIDFromContext(r.Context()))
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if _, ok := sessionFrom(r.Context()); ok {
		http.Redirect(w, r, "/play", http.StatusFound)
		return
	}
	a.render(w, r, "index.html", nil)
}

// handlePlexStart creates a PIN and redirects the browser to Plex.
// Anonymous by design: there is no session to CSRF-protect yet, and a
// created PIN harms no one (it simply expires).
func (a *App) handlePlexStart(w http.ResponseWriter, r *http.Request) {
	pin, err := a.Plex.CreatePin(r.Context())
	if err != nil {
		a.Log.Error("plex create pin", "error", err)
		http.Error(w, "could not start Plex login", http.StatusBadGateway)
		return
	}
	a.pinCreatedAt.Store(pin.ID, time.Now())
	// Pin binding (spec ai-specs/20261214-forensic-logging-and-auth-hardening.md
	// §approach 4): the browser that starts the flow proves it at the
	// callback, closing the pin-race session hijack.
	http.SetCookie(w, a.pinCookie(pin.ID))
	http.Redirect(w, r, plexauth.AuthURL(a.clientID, a.AppURL, pin), http.StatusFound)
}

// handlePlexCallback checks the PIN once and renders either the session
// redirect, awaiting-refresh interstitial, or the rejection page.
func (a *App) handlePlexCallback(w http.ResponseWriter, r *http.Request) {
	pinID, err := strconv.ParseInt(r.URL.Query().Get("pin"), 10, 64)
	if err != nil || pinID <= 0 {
		http.Error(w, "missing pin", http.StatusBadRequest)
		return
	}
	// The callback must come from the browser that started this pin, or an
	// attacker polling a guessed pin id would collect the victim's session.
	if c, cerr := r.Cookie(pinCookieName); cerr != nil ||
		subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.pinToken(pinID))) != 1 {
		a.securityEvent(r, "pin_mismatch", "callback without matching start cookie")
		a.renderError(w, r, "That login link expired. Try signing in again.")
		return
	}
	if created, ok := a.pinCreatedAt.Load(pinID); ok {
		if time.Since(created.(time.Time)) > pinTimeout {
			a.pinCreatedAt.Delete(pinID)
			a.securityEvent(r, "pin_expired", "callback after pin timeout")
			a.renderError(w, r, "That login link expired. Try signing in again.")
			return
		}
	}

	token, status, err := a.Plex.PinToken(r.Context(), pinID)
	if err != nil {
		a.Log.Error("plex pin check", "error", err, "pin", pinID)
		http.Error(w, "could not check login", http.StatusBadGateway)
		return
	}
	switch status {
	case plexauth.PinPending:
		w.Header().Set("Refresh", "3")
		a.render(w, r, "waiting.html", nil)
		return
	case plexauth.PinExpired:
		a.pinCreatedAt.Delete(pinID)
		a.securityEvent(r, "pin_expired", "plex reports pin expired")
		a.renderError(w, r, "That login link expired. Try signing in again.")
		return
	}

	// Token is used exactly once for identity, then discarded (D7).
	plexUser, err := a.Plex.User(r.Context(), token)
	if err != nil {
		a.Log.Error("plex user lookup", "error", err)
		http.Error(w, "could not complete login", http.StatusBadGateway)
		return
	}

	userID, err := a.roundUser(r.Context(), plexUser.ID)
	if err != nil {
		a.Log.Error("round user", "error", err)
		http.Error(w, "could not complete login", http.StatusInternalServerError)
		return
	}
	if userID == 0 {
		if a.SeerrConfigured {
			// Rejected login (D20 gate 1): no session, audited, logged —
			// with the source address so unknown-account probes are traceable.
			a.securityEvent(r, "login_rejected", "plex account not in seerr users")
			if a.Privacy != nil {
				_ = a.Privacy.AuditEvent(r.Context(), 0, "login_rejected",
					strconv.FormatInt(plexUser.ID, 10),
					fmt.Sprintf("unknown plex account ip=%s ua=%s",
						a.clientIP(r), truncate(r.UserAgent(), 80)))
			}
			a.render(w, r, "rejected.html", nil)
			return
		}
		// Single-source install (no Seerr roster to vet housemates): the
		// Plex login anchors the identity locally, parked until an admin
		// approves it in the UI.
		userID, err = a.createUserFromPlex(r.Context(), plexUser)
		if err != nil {
			a.Log.Error("create plex user", "error", err)
			http.Error(w, "could not complete login", http.StatusInternalServerError)
			return
		}
		a.securityEvent(r, "login_parked", "new account on single-source install")
		if a.Privacy != nil {
			_ = a.Privacy.AuditEvent(r.Context(), userID, "login_pending",
				strconv.Itoa(userID), "new plex account")
		}
		a.render(w, r, "pending.html", map[string]any{"Name": plexUser.Username})
		return
	}
	if a.RequireApproval {
		var approved int
		if err := a.DB.QueryRowContext(r.Context(),
			`SELECT access_approved FROM users WHERE id = ?`, userID).Scan(&approved); err == nil && approved != 1 {
			a.securityEvent(r, "login_parked", "approval required")
			if a.Privacy != nil {
				_ = a.Privacy.AuditEvent(r.Context(), userID, "login_blocked",
					strconv.Itoa(userID), "approval required")
			}
			a.render(w, r, "pending.html", map[string]any{"Name": a.userBaseName(r, userID)})
			return
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if err := a.touchLogin(r.Context(), userID, now); err != nil {
		a.Log.Error("touch login", "error", err)
		http.Error(w, "could not complete login", http.StatusInternalServerError)
		return
	}
	a.pinCreatedAt.Delete(pinID)

	sess, err := a.Sessions.Create(r.Context(), userID)
	if err != nil {
		a.Log.Error("create session", "error", err)
		http.Error(w, "could not complete login", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, sessionCookie(sess, a.AppURL))
	http.Redirect(w, r, "/play", http.StatusFound)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(hostSessionCookie); err == nil {
		_ = a.Sessions.Delete(r.Context(), c.Value)
	} else if c, err := r.Cookie(plainSessionCookie); err == nil {
		_ = a.Sessions.Delete(r.Context(), c.Value)
	}
	http.SetCookie(w, clearedSessionCookie(a.AppURL))
	http.Redirect(w, r, "/", http.StatusFound)
}

// pinCookieName is the short-lived cookie binding a Plex PIN to the browser
// that started the login (spec ai-specs/20261214-forensic-logging-and-auth-
// hardening.md §approach 4).
const pinCookieName = "snitchlist_pin"

// pinToken is the HMAC binding-cookie value for a pin id; the key derives
// from the stable Plex client id, so tokens die with the installation.
func (a *App) pinToken(pinID int64) string {
	mac := hmac.New(sha256.New, []byte("snitchlist-pin:"+a.clientID))
	mac.Write(strconv.AppendInt(nil, pinID, 10))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *App) pinCookie(pinID int64) *http.Cookie {
	return &http.Cookie{
		Name:     pinCookieName,
		Value:    a.pinToken(pinID),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(a.AppURL, "https://"),
		MaxAge:   int((6 * pinTimeout).Seconds()),
	}
}

// createUserFromPlex inserts a local user row for a Plex identity sync has
// never seen (single-source installs). access_approved starts at 0: with no
// Seerr roster, an admin approves in the UI. synced_at is set to login time;
// if Seerr is configured later, sync matches this row by plex_id and
// self-heals it.
func (a *App) createUserFromPlex(ctx context.Context, u plexauth.User) (int, error) {
	res, err := a.DB.ExecContext(ctx, `
		INSERT INTO users (plex_id, plex_username, display_name, access_approved,
			deleted, synced_at)
		VALUES (?, ?, ?, 0, 0, ?)`,
		u.ID, u.Username, u.Username,
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return int(id), nil
}

// roundUser maps a Plex ID to an active Seerr user ID; 0 means no match.
func (a *App) roundUser(ctx context.Context, plexID int64) (int, error) {
	var id int
	err := a.DB.QueryRowContext(ctx,
		`SELECT id FROM users WHERE plex_id = ? AND deleted = 0`, plexID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (a *App) touchLogin(ctx context.Context, userID int, now string) error {
	_, err := a.DB.ExecContext(ctx, `
		UPDATE users SET
			first_login_at = COALESCE(first_login_at, ?),
			last_login_at = ?
		WHERE id = ?`, now, now, userID)
	return err
}

func (a *App) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := a.Tmpl.ExecuteTemplate(w, name, data); err != nil {
		a.Log.Error("render", "template", name, "error", err)
	}
}

func (a *App) renderError(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	a.Tmpl.ExecuteTemplate(w, "error.html", map[string]string{"Message": msg}) //nolint:errcheck
}

// joinNames renders a name list in readable English: "A", "A and B",
// "A, B, and c" (Oxford comma for three or more). Deliberately simple —
// no grammar engine, just legible lists (playtest feedback).
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
}
