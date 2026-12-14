# Forensic logging & auth-flow hardening

Status: **APPROVED by owner 2026-12-14** (direct instruction: "Let's go
ahead with this forensic logging and auth hardening spec and implement it
right now"). Shipped as v0.15.0. Owner instruction that motivated it
(verbatim): "I do want to know when someone tried to
authenticate but wasn't found in our users DB. I do wanna know the IP address
of where requests are coming from. I just need to have enough forensic data
to trace what happened in the event that we have attackers or an exploit or
something like that … I also want you to verify what the mechanism is that
allows or disallows admin access … just wanna rule out a path-based attack
and similar dumb things."

## Problem statement

The deployment is now exposed beyond the local network (via a Cloudflare
tunnel, limited audience), so logs are the only after-the-fact record.
Current state, verified by reading the code and firing requests at a local
instance on 2026-12-14:

1. **The request log line carries no identity.** `internal/web/logging.go`
   logs method, path, status, and duration — nothing else. No client IP, no
   user agent, no session user, no correlation id. "Who requested what, from
   where" is unanswerable from logs today.
2. **The event the owner most cares about is the least traceable.** A Plex
   login from an account unknown to the users table is logged (`login
   rejected: plex account not in seerr users`) and audited (`login_rejected`
   in `audit_log`), but neither record carries the source IP or user agent.
3. **Proxy headers are trusted where configured, and that trust is
   spoofable at the edge.** `clientIP` (design doc §18.6 rate limiting)
   reads `CF-Connecting-IP` / `X-Forwarded-For` only when
   `TRUST_PROXY_HEADERS` is set (the tunnel deployment sets it). Anyone who
   can reach the app's port directly — not through the tunnel — can forge
   both headers: rate-limit evasion, and poisoned forensic IPs. Logs should
   record the proxy-derived IP *and* the true TCP peer on every line so
   spoofing is visible instead of invisible.
4. **Security rejections are not distinct events.** CSRF rejection (403),
   rate-limit (429), expired pin, and parked login produce ordinary log lines
   or nothing at all; none is marked as a security event.
5. **The Plex PIN is not bound to the browser that started it.**
   `/auth/plex/start` creates a pin and redirects; `/auth/callback` accepts
   any pin id without proving the same browser started it. An attacker who
   learns an in-flight pin id and polls `/auth/callback?pin=N` before the
   victim's browser completes the flow receives the approving victim's
   session cookie once they approve. Pin ids are large and unpredictable, so
   this is a race, not a brute force — but it is the one real auth-flow hole
   found during verification.
6. **No log rotation.** Container json-file logs grow unbounded on every
   instance.

### Admin-mechanism verification (premise for this spec, not a question)

How admin access is decided, verified by code reading:

- Identity comes **only** from server-side sessions: a row in `sessions`
  resolved from an HttpOnly, SameSite=Lax, host-only cookie (`Secure` when
  `APP_URL` is https). Nothing in a path, header, or IP grants access.
- `GET /admin` and `POST /admin` (exact method+pattern routes) sit behind
  `requireSession` (anonymous → 302 to `/`); each handler re-checks
  `isAdmin(sess)` internally: `ADMIN_SEERR_IDS` env list, or
  `users.is_admin = 1 OR users.is_game_admin = 1` (the Seerr admin bit is
  re-synced each pass; game admins are promoted in the UI).
- Every unsafe method with a session is CSRF-checked (header or `_csrf`
  form field); authenticated pages send `Cache-Control: no-store`.
- Rate limits: 20/min/IP on auth endpoints, 600/min/IP global (per-IP fixed
  window, in-memory; design doc §18.6).

Path-based attack battery (unauthenticated, local instance, 2026-12-14):

| Request | Result |
|---|---|
| `/admin`, `/%61dmin` | 302 to login (routed correctly, no content) |
| `/Admin`, `/admin/`, `/admin;x=1`, `/admin%20`, `/admin%2f`, `/admin/..;/` | 404 |
| `//admin`, `/./admin`, `/admin/.`, `/static/../admin` | 307 clean-redirect → 302 |
| `/static/..%2f..%2f..%2fetc%2fpasswd`, `/static/%2e%2e/…` | 404 (jailed embedded FS) |
| `POST /admin` (no session, no CSRF) | 302 |
| `HEAD /admin` / `TRACE /admin` | 302 / 405 |

**Conclusion: no path-based admin bypass exists.** Go's `ServeMux` cleans
paths and matches method+exact patterns; the static server is a jailed
`http.FS`. The mechanism is sound; what it lacks is *observability*.

## Approach

1. **Enrich the request log** (`internal/web/logging.go`): add `ip`
   (proxy-derived, per existing `clientIP` rules), `ip_peer` (TCP
   `RemoteAddr` host — never spoofable), `ua`, `user` (session user id when
   present), `req_id` (8-hex random, echoed as an `X-Request-Id` response
   header), and `query` (raw query string, truncated at 200 bytes; no
   secrets live in query params today and a code comment will say so). One
   JSON line per request, same logger.
2. **Security event helper** (`internal/web/security.go`):
   `securityEvent(w, r, event, detail)` emits `slog.Warn("security", …)`
   with event name plus ip/ip_peer/ua/user/path/req_id. Call sites: CSRF
   rejection, rate-limit 429, login rejected, login parked, pin expired.
   The login-rejected audit row's `detail` string gains `ip=… ua=…`.
3. **Correlation**: `req_id` travels in the request context; panic recovery
   and security events include it, so one request is traceable across log
   lines and audit rows.
4. **PIN binding** (finding 5): `/auth/plex/start` sets an HttpOnly,
   SameSite=Lax short-lived cookie holding an HMAC of the pin id (HMAC key
   derived from the existing stable client-id setting); `/auth/callback`
   requires the cookie's pin to match the `pin` query param, else renders
   the expired-link page and logs a security event. UX unchanged; failure
   mode is "sign in again".
5. **Rotation** (finding 6): compose log options `max-size: 10m`,
   `max-file: 3` on the app service, in the repo compose and in each
   deployment's compose (separate ops commit).
6. **No schema changes.** Audit rows keep their shape; only the `detail`
   string gains ip/ua text. No new tables, no retention jobs.

Out of scope: IP allow/deny lists, fail2ban-style blocking, external log
shipping, request-body logging (bodies contain guesses and names — not
needed for forensics and privacy-negative), metrics dashboards.

## Files to touch

- `internal/web/logging.go` — enriched request line, req_id generation.
- `internal/web/middleware.go` — CSRF rejection and rate-limit events;
  req_id context helper.
- `internal/web/security.go` — `securityEvent` helper.
- `internal/web/auth.go` — PIN-binding cookie at start + check at callback;
  enrich login-rejected log/audit with ip/ua; req_id into recovery log.
- `internal/web/sessions.go` — reuse the session-cookie constructor for the
  pin-binding cookie (identical flags).
- `internal/web/auth_test.go`, `internal/web/security_test.go` — new tests.
- `compose.yaml` — log options (repo instance).
- `README.md` — one paragraph in the privacy section: what gets logged
  (IPs, user agents) and why.
- `VERSION` — minor bump to 0.15.0 in the same commit.

## Risks

- **Logs now contain player IPs and user agents.** Accepted by the owner
  (house-internal deployment, forensic purpose); disclosed in the README
  privacy section.
- Enriched log lines grow volume (~2× bytes per line); at deployment traffic
  levels (hundreds of requests/day) this is irrelevant, and rotation caps it.
- The PIN-binding cookie could force a re-login if it is lost between start
  and callback; that failure mode is acceptable, visible, and logged.
- `query` logging could someday leak a secret added to a URL; mitigated by
  truncation plus a code comment forbidding secrets in query params.

## Testing plan

- Unit: the request log line contains ip/ip_peer/ua/user/req_id; a spoofed
  `CF-Connecting-IP` is ignored when `TRUST_PROXY_HEADERS` is false and both
  addresses are recorded when true; CSRF rejection emits a security event
  with ip; rate-limit 429 emits an event; login-rejected audit detail
  contains ip/ua.
- Unit: PIN binding — callback with a mismatched or missing cookie is
  rejected and logged; a matched cookie completes the fixture login.
- Re-run the path battery above against the rebuilt local instance and
  confirm identical results (no routing regressions from the cookie work).
- `make test` + `make vuln` green; deploy to the local instance and verify
  `/healthz` plus one login round-trip; then tag v0.15.0, release through
  the pipeline, and flip each deployment to the new image.