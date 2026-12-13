// snitchlist: a request-and-watch guessing game over your media server data.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/glarizza/snitchlist/internal/config"
	"github.com/glarizza/snitchlist/internal/game"
	"github.com/glarizza/snitchlist/internal/plexauth"
	"github.com/glarizza/snitchlist/internal/privacy"
	"github.com/glarizza/snitchlist/internal/seerr"
	"github.com/glarizza/snitchlist/internal/store"
	"github.com/glarizza/snitchlist/internal/sync"
	"github.com/glarizza/snitchlist/internal/tautulli"
	"github.com/glarizza/snitchlist/internal/version"
	"github.com/glarizza/snitchlist/internal/watchsync"
	"github.com/glarizza/snitchlist/internal/web"
)

func main() {
	// -healthcheck: probe our own /healthz and exit 0/1. Used as the
	// Docker healthcheck since the distroless runtime has no shell.
	healthcheck := flag.Bool("healthcheck", false, "probe /healthz and exit")
	flag.Parse()
	if *healthcheck {
		os.Exit(runHealthcheck())
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func runHealthcheck() int {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if addr[0] == ':' {
		addr = "localhost" + addr
	}
	url := "http://" + addr + "/healthz"
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck: status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	var logLevel slog.Level
	if err := logLevel.UnmarshalText([]byte(strings.ToLower(cfg.LogLevel))); err != nil {
		return fmt.Errorf("LOG_LEVEL: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	// First line out the door is always the build identity (version, commit,
	// branch, mode) — the ops trail for "what is actually deployed".
	log.Info(version.Short())

	db, err := store.Open(filepath.Join(cfg.DataDir, "snitchlist.db"))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	client := seerr.New(cfg.SeerrURL, cfg.SeerrAPIKey)
	syncer := &sync.Syncer{
		DB:           db,
		Client:       client,
		Log:          log,
		StartDate:    cfg.DataStartDate,
		HasStartDate: cfg.HasStartDate,
	}

	// Watch sync (optional; design doc §18.2 — aggregate-only).
	var watchSyncer *watchsync.Syncer
	if watchsync.Configured(cfg.TautulliURL, cfg.TautulliKey) {
		watchSyncer = &watchsync.Syncer{DB: db, Client: tautulli.New(cfg.TautulliURL, cfg.TautulliKey), Log: log}
		log.Info("watch sync enabled", "filter", cfg.RoundFilter)
	} else if cfg.TautulliURL != "" || cfg.TautulliKey != "" {
		log.Warn("TAUTULLI_URL/TAUTULLI_API_KEY half-configured; watch sync disabled")
	}

	// Web app: Plex service gets its stable client ID from the app (stored
	// in settings so it survives restarts).
	plexSvc := plexauth.NewHTTPService("")
	app, err := web.NewApp(db, plexSvc, cfg.AppURL, log)
	if err != nil {
		return fmt.Errorf("init web app: %w", err)
	}
	plexSvc.ClientIdentifier = app.ClientID()
	app.Game = &game.Game{DB: db, Options: cfg.RoundOptions, GuessesPerRound: cfg.GuessesPerRound,
		WatchFilter: cfg.RoundFilter}
	app.Seerr = client
	app.Privacy = &privacy.Service{DB: db}
	tzLoc, tzErr := time.LoadLocation(cfg.TZ)
	if tzErr != nil {
		log.Warn("bad TZ, using UTC", "tz", cfg.TZ, "error", tzErr)
		tzLoc = time.UTC
	}
	app.Sets = &game.Sets{DB: db, Game: app.Game, Loc: tzLoc}
	app.AdminSeerrIDs = cfg.AdminSeerrIDs
	app.OptedOutCanPlay = cfg.OptedOutCanPlay
	app.RequireApproval = cfg.RequireApproval
	app.TrustProxyHeaders = cfg.TrustProxyHeaders
	// Per-IP blunt-force protection (§18.6): login endpoints get a tight
	// limit; everything else a generous global cap.
	app.AuthLimiter = web.NewIPLimit(20, time.Minute)
	app.GlobalLimiter = web.NewIPLimit(600, time.Minute)
	app.RunSync = func() {
		runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := syncer.RunOnce(runCtx); err != nil {
			log.Error("manual sync failed", "error", err)
		} else {
			log.Info("manual sync complete")
		}
	}

	if !strings.HasPrefix(cfg.AppURL, "https://") &&
		!strings.Contains(cfg.AppURL, "localhost") && cfg.AppURL != "" {
		log.Warn("APP_URL is not https — cookies lose Secure/__Host protection; " +
			"set an https APP_URL before exposing this app beyond localhost")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Background sync: once at startup, then every SYNC_INTERVAL.
	// Seerr being unreachable never stops the HTTP server (design doc §10).
	go func() {
		ticker := time.NewTicker(cfg.SyncInterval)
		defer ticker.Stop()
		for {
			sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			res, err := syncer.RunOnce(sctx)
			cancel()
			if err != nil {
				log.Error("sync failed; serving cached data", "error", err)
			} else {
				log.Info("sync complete",
					"users", res.Users, "requests", res.Requests,
					"mediaAdded", res.MediaAdded, "metadataUpdated", res.MetaUpd)
			}
			if watchSyncer != nil {
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Minute)
				if _, werr := watchSyncer.RunOnce(wctx); werr != nil {
					log.Error("watch sync failed; serving cached data", "error", werr)
				}
				wcancel()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           app.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shCtx)
	}
}
