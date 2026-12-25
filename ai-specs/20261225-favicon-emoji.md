# Favicon: the house clapperboard, served at /favicon.ico

Status: **APPROVED by owner 2026-12-25** (direct instruction, verbatim):
"let's serve up a favico then and fix that 404 error. Let's use the same
director clapper board emoji that is at the top of the main game screen as
the favico. I wanna reduce error codes."

## Problem statement

Every browser visit to the app logs a `GET /favicon.ico -> 404` (and iOS
add-to-home-screen attempts log `apple-touch-icon*.png -> 404`). Verified in
the debian-plex access log on 2026-12-25: 14 of the ~33 anonymous external
lines were icon 404s — pure noise in a log whose job is signal (the
forensic-logging spec, `20261214-forensic-logging-and-auth-hardening.md`).

## Approach

- Embed `internal/web/static/favicon.svg`: an SVG whose `<text>` is the same
  🎬 the game screens render (`play.html`, `index.html`), so each device
  draws it in its own system emoji font — byte-identical intent, zero build
  tooling. (ImageMagick on the dev machine cannot rasterize Apple Color
  Emoji — verified 2026-12-25, renders monochrome tofu — hence SVG-text
  rather than a pre-rendered PNG/ICO.)
- Serve it at `/favicon.ico` with `image/svg+xml`: browsers accept SVG
  favicons from any path, `/favicon.ico` included, so **no template change**
  and no extra browser request. `Cache-Control: public, max-age=86400`.
- `/static/favicon.svg` comes for free from the embedded static allowlist.

## Known gap

`apple-touch-icon*.png` still 404s: iOS home-screen icons need a real PNG,
and serving SVG bytes at a `.png` path would be a wrong-type lie that iOS
rejects anyway. If it ever matters, vendor a Twemoji PNG or supply an image;
until then those 404s stay (iOS add-to-home-screen only).

## Files to touch

- `internal/web/static/favicon.svg` — the asset.
- `internal/web/static.go` — `handleFavicon`.
- `internal/web/auth.go` — the `GET /favicon.ico` route.
- `internal/web/static_test.go` — pins 200 + content-type + glyph, and the
  `/static/` path.

## Testing plan

`TestFaviconEmojiServed` (new) + full `make test`; local container rebuild
and owner playtest per the §6 workflow rule before any PR.

## Rollout

branch → local container → owner playtest → PR → merge → release → deploy.