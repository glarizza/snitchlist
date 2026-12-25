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

## iOS home-screen icon (the "known gap", now closed)

Owner follow-up 2026-12-25: "let's get an ACTUAL PNG file that iOS Home
screen icons can use so it isn't an avenue for a 404 error."

- `internal/web/static/apple-touch-icon.png`: 180x180 opaque PNG, served at
  `/apple-touch-icon.png` and `/apple-touch-icon-precomposed.png` (the two
  paths iOS probes), `image/png`, day-long cache.
- Provenance: rendered from this repo's own `favicon.svg` by WebKit via
  `qlmanage -t -s 180` — i.e. the same system emoji glyph (Apple Color
  Emoji) the game screens draw, no third-party emoji art and therefore no
  license burden. Documented dead ends: ImageMagick cannot read Apple Color
  Emoji (monochrome tofu), headless Chrome renders the glyph blank (no emoji
  font in its headless font config), Twemoji/OpenMoji CDN paths 404'd.
- The tile is opaque (QuickLook composites it); iOS applies its own rounded
  mask on top, which is the standard arrangement.

## Files to touch

- `internal/web/static/favicon.svg` — the SVG asset.
- `internal/web/static/apple-touch-icon.png` — the iOS PNG (qlmanage render).
- `internal/web/static.go` — `handleFavicon`, `handleAppleTouchIcon`.
- `internal/web/auth.go` — the three routes.
- `internal/web/static_test.go` — pins 200 + content-type + glyph, the
  `/static/` path, and PNG magic bytes on both apple-touch-icon paths.

## Testing plan

`TestFaviconEmojiServed` (new) + full `make test`; local container rebuild
and owner playtest per the §6 workflow rule before any PR.

## Rollout

branch → local container → owner playtest → PR → merge → release → deploy.