# Proxy headers and trusted proxies

How this application identifies the real client behind a proxy, and how to
configure it correctly — with the Cloudflare Tunnel as the reference
deployment.

## Why this exists

Client-IP identification is the foundation of two protections: per-IP rate
limits (blunt-force protection on the login endpoints and a global cap) and
the forensic access log (who touched what, from where). Both are only as
trustworthy as the source of the IP. A directly-reachable instance that trusts
`X-Forwarded-For` or `CF-Connecting-IP` unconditionally lets any caller set
their own IP per request: rate limits become per-spoof-key instead of per-IP,
and the forensic log records a fiction.

Two environment variables close that hole:

| Variable | Default | Meaning |
|---|---|---|
| `TRUST_PROXY_HEADERS` | unset (`0`) | Master switch: "this instance sits behind a proxy." When unset, proxy headers are **never** believed, no matter what `TRUSTED_PROXIES` says. |
| `TRUSTED_PROXIES` | empty | Comma-separated list of IPs or CIDRs — the TCP peers allowed to *supply* proxy headers. Bare IPs expand to host routes (`/32`, `/128`). A malformed value is a **startup config error**: the app refuses to boot rather than run with a typo'd trust list. |

They are a pair: `TRUST_PROXY_HEADERS=1` alone with an empty
`TRUSTED_PROXIES` trusts nobody (safe, but see *Degraded mode* below).

## How the client IP is resolved

For every request the app computes one client IP (in
`internal/web/middleware.go`, `clientIP`):

1. If `TRUST_PROXY_HEADERS=1` **and** the socket peer (`RemoteAddr`) is in
   `TRUSTED_PROXIES`:
   1. the **last** entry of `X-Forwarded-For`, if present;
   2. otherwise `CF-Connecting-IP`, if present;
2. otherwise (no trust, or untrusted peer): the socket peer.

Why the *last* XFF entry: a trusted proxy either replaces a client-supplied
`X-Forwarded-For` or appends the real client to it — in both shapes the entry
the proxy itself contributed is last, so a client cannot poison the resolved IP
by pre-seeding the chain. Cloudflare and Caddy-style proxies both satisfy this.

Why `CF-Connecting-IP` is only a fallback: Cloudflare sets it authoritatively
at the edge, but a *non-Cloudflare* trusted proxy may pass a client-supplied
`CF-Connecting-IP` through untouched (Caddy does). Consulting it only when
`X-Forwarded-For` is absent keeps that passthrough from mattering in practice.
If your trusted proxy sets neither header and forwards client headers verbatim,
strip inbound `CF-Connecting-IP` at that proxy — the fallback would otherwise
inherit the client's value.

### `X-Forwarded-Proto` and the HTTPS redirect

When `APP_URL` is an `https://` URL the app enforces HTTPS by redirecting
plain-HTTP requests — unless the request already arrived over TLS or is marked
`X-Forwarded-Proto: https` **by a trusted peer**. A direct caller cannot opt
out of the redirect by setting that header themselves. `/healthz` is exempt so
plain-HTTP container probes keep working.

### Where the resolved IP shows up

- **Rate limiters**: the login endpoints (`/auth/plex/start`, `/auth/callback`)
  and the global cap bucket by this IP.
- **Access log** (`LOG_DIR/access.log`, one JSON line per request): `ip` is the
  resolved client IP; `ip_peer` is always the true TCP peer, never spoofable.
  A divergence between the two fields is *visible forgery in progress* —
  exactly what you want in a forensic trail. `req_id` joins access-log lines
  to app-log and audit rows.
- **Security events** (rate-limit rejections, login rejections, pin mismatches)
  carry the same pair.

## Cloudflare Tunnel deployments (reference shape)

Topology: internet → Cloudflare edge (proxied DNS) → Cloudflare Tunnel
(`cloudflared`) → your origin service. The edge sets `CF-Connecting-IP` and
`X-Forwarded-For` on every proxied request; `cloudflared` forwards origin
request headers as received. **The origin's TCP peer is whatever address
`cloudflared` dials from — not the visitor.** `TRUSTED_PROXIES` must name that
address, or the app sees every visitor as the tunnel and buckets them all into
one rate-limit key.

Which address to list depends on how `cloudflared` reaches your app:

| Shape | TCP peer the app sees | List this in `TRUSTED_PROXIES` |
|---|---|---|
| `cloudflared` as a sibling container on the same compose network (tunnel ingress `http://app:8080`) | the `cloudflared` container's IP on the Docker bridge | the bridge range `172.16.0.0/12`, or narrower: the compose network's subnet (e.g. `172.28.0.0/24` via network `ipam`) |
| `cloudflared` installed on the host (systemd), app in a container with a published port | the host's vantage point on the bridge (often `172.17.0.1` or the runtime's gateway IP) | that host address, discovered via `ip_peer` (below) |
| Tunnel ingress points at another reverse proxy (Caddy, nginx) which proxies to the app | that proxy's address | the proxy's address/CIDR; ensure it sets `X-Forwarded-For` (Caddy does by default) |

Docker Compose example — the tightest shape, with **no published port at all**
(tunnel ingress dials the app by service name on the shared network, so the
origin is unreachable from anywhere except the tunnel):

```yaml
services:
  app:
    image: ghcr.io/glarizza/snitchlist:v0.22.0
    environment:
      TRUST_PROXY_HEADERS: "1"
      # Docker bridge range: where a sibling cloudflared container dials from.
      # Narrow to the compose network's subnet if you pin one via ipam.
      TRUSTED_PROXIES: "172.16.0.0/12"
    expose:
      - "8080"          # compose-network only; nothing published to the host
  cloudflared:
    image: cloudflare/cloudflared:latest
    command: tunnel run
    environment:
      TUNNEL_TOKEN: ${TUNNEL_TOKEN}
    # Cloudflare dashboard → tunnel → public hostname:
    #   snitchlist.example.com → http://app:8080
```

The Docker-CIDR entry is deliberately broad and the tradeoff is explicit: any
container on the host's Docker network then counts as a trusted peer. A
compromised neighbor container is already a host-level compromise, so this is
accepted — but if you want tighter, pin the compose network's subnet.

### Discovering the peer, and verifying trust

1. Send one real request through the tunnel, then read the access log on the
   host: the `ip_peer` field is the exact address the app saw as the TCP peer.
   The `ip` field should equal your visitor's public IP.
2. If `ip` shows the tunnel/proxy address for every visitor, `TRUSTED_PROXIES`
   is missing the real peer — add the address from `ip_peer` and redeploy.
3. Spoof check (only meaningful if the origin port is reachable from somewhere
   you can test from): send the origin a request directly with
   `CF-Connecting-IP: 1.2.3.4` and `X-Forwarded-For: 5.6.7.8` from a source
   *not* in `TRUSTED_PROXIES`. The access-log line must show
   `ip == ip_peer ==` the real source: headers ignored.

### Cloudflare Access (Zero Trust) is orthogonal

Putting a Cloudflare Access application in front of the tunnel hostname
authenticates visitors *at the edge, before the tunnel*. It does not change any
header semantics above, and it can be enabled or disabled independently of this
configuration. One consequence worth knowing: while Access is enabled, visitors
it rejects never reach the origin, so they produce **no access-log line** — the
access log shows traffic that passed Access (and the app's own login), not the
full knock traffic at the edge.

## Other proxy shapes

- **LAN reverse proxy (Caddy, nginx, …):** set `TRUST_PROXY_HEADERS=1` and the
  proxy's address in `TRUSTED_PROXIES`. Caddy sets `X-Forwarded-For` to the
  connecting client by default; the last-entry rule covers both replace and
  append behaviors. Remember Caddy passes client-supplied `CF-Connecting-IP`
  through untouched — harmless here because `X-Forwarded-For` is consulted
  first, but strip it anyway if you add proxies that set no XFF.
- **Directly exposed instance (not recommended):** leave
  `TRUST_PROXY_HEADERS` unset. The socket peer is then the only client identity,
  spoofing is structurally impossible, and rate limits key on the real source.
  Trusted-proxy validation neutralizes *header* spoofing on any path, but it
  does not make direct exposure safe or desirable.

## Configuration matrix

| Deployment | `TRUST_PROXY_HEADERS` | `TRUSTED_PROXIES` | Resolved `ip` |
|---|---|---|---|
| Local dev, direct | unset | unset | socket peer (correct) |
| Cloudflare Tunnel, sibling `cloudflared` | `1` | Docker bridge CIDR or net subnet | visitor IP |
| Cloudflare Tunnel + Access | `1` | same as above | visitor IP (Access-rejected visitors absent) |
| LAN reverse proxy | `1` | proxy IP/CIDR | LAN client IP |
| Directly exposed | unset | (ignored) | socket peer |
| Trust on, list empty/wrong | `1` | — | proxy address (degraded mode, below) |

### Degraded mode (loud, safe-side, env-fixable)

If `TRUST_PROXY_HEADERS=1` ships without a correct `TRUSTED_PROXIES`, nothing
breaks silently: proxy headers are ignored, `ip` collapses to the proxy
address, and **every visitor behind that proxy shares one rate-limit bucket** —
one noisy visitor can throttle the rest. That is the safe-side failure (no
spoofing, no data loss), it is visible in the access log (`ip` == `ip_peer` ==
proxy address for everyone), and the fix is an env change. Still: deploy the
image and the trust list together, and verify with step 1 above.

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| Every visitor's `ip` is the proxy/container IP; one noisy visitor rate-limits everyone | real peer missing from `TRUSTED_PROXIES` (or list empty) | read `ip_peer` in the access log; add that CIDR; redeploy |
| App refuses to start with a config error | `TRUSTED_PROXIES` parse failure (fail-fast by design) | fix the value (bare IP or CIDR, comma-separated) |
| Proxy headers never honored | `TRUST_PROXY_HEADERS` unset/`0` — the master switch | set it to `1` alongside the list |
| Unexpected 301 to HTTPS behind a proxy | `X-Forwarded-Proto` not believed: peer not in `TRUSTED_PROXIES` | add the peer |
| Spoofed IP in logs from a *listed* source that is not Cloudflare | that proxy sets no XFF and forwards client headers verbatim; the `CF-Connecting-IP` fallback inherited a client value | strip inbound `CF-Connecting-IP` at that proxy, or make it set XFF |
| Spoofed IP in logs from an *unlisted* source | should be structurally impossible | re-check the list for over-broad ranges (e.g. `0.0.0.0/0`) |

## Code map (for contributors)

- `internal/config/config.go` — `TRUSTED_PROXIES` parsing/validation (fail-fast)
- `internal/web/middleware.go` — `fromTrustedProxy`, `clientIP`, per-IP limiters
- `internal/web/security.go` — `httpsRedirect` (trusted `X-Forwarded-Proto`), security events
- `internal/web/logging.go` — access-log line fields (`ip`, `ip_peer`, `req_id`)
- `internal/logfile/sink.go` — `access.log` / `snitchlist.log` sinks under `LOG_DIR`