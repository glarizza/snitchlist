# Dual-sink log persistence — every line survives every deploy

Date: 20261215
Status: proposed — implementation begins after approval in conversation
Related: `20261214-forensic-logging-and-auth-hardening.md` (the per-request
tracing lines this feature exists to preserve).

## Problem statement

Container logs die with the container. Docker serializes stdout to
`/var/lib/docker/containers/<id>/`, and a deploy that recreates the container
deletes that directory with it; within a container's life, rotation
(`max-size` × `max-file`) trims the oldest chunks. A playtest window on
20261214 was lost this way: the game data survived in the database, the
access traces did not. Two requirements pull in opposite directions:

1. Retain **every** log line across container deploys and host reboots,
   without centralized log aggregation.
2. `docker logs` — and the operations console's container-log view, which
   reads the container's log driver — must keep working unchanged.

No single docker-native mechanism satisfies both. The journald driver empties
`docker logs` (and is subject to journal vacuum, so it does not guarantee
"all" either). Host-side capture of `docker logs` has a gap window between
the last capture and a recreate's deletion. Intercepting container deletion
or relocating docker's log directory is not possible: docker owns
`/var/lib/docker/containers` and takes the files at removal.

## Approach

Dual sink at the application layer: one log stream, two writers. Stdout
continues exactly as today (json-file driver, `docker logs`, console view),
and the same lines append to a file under an operator-chosen directory. One
handler over an `io.MultiWriter`, not two loggers — so the console copy and
the retained copy cannot drift.

- New optional env knob `LOG_DIR`. Unset or empty (the default): the file
  sink is disabled and behavior is byte-identical to today. Opt-in protects
  every deployment that does not want a file.
- When set: `<LOG_DIR>/snitchlist.log` is opened `O_APPEND|O_CREATE` and the
  logger writes through `io.MultiWriter(os.Stdout, file)`. Same JSON
  handler, same level, same lines in both places.
- **Appending is the default mode, not a special case.** An existing file —
  the normal case on every deploy — receives new lines after the old ones.
  No code path in the app truncates, rotates, or deletes the file. Starting
  fresh is an operator act (`mv snitchlist.log aside`), standard Unix,
  unsurprising to anyone who has ever managed a daemon log.
- **Line atomicity.** The JSON handler performs one `write()` per record and
  `O_APPEND` makes seek-plus-write atomic, so lines cannot interleave
  mid-line even under pathological overlap.
- **Deploy boundaries are visible, not invented.** The build-identity line —
  already the first line out the door on every container life — lands in the
  file, so reading top-to-bottom shows where each deploy started without any
  marker machinery.
- **Degrades, never crashes.** An unwritable directory (permissions,
  read-only mount) produces one startup warning and then stdout-only
  operation. A logging problem never takes the game down.
- **No rotation by default.** "Retain everything" is the requirement; disk
  bounding is a deferred knob with no caller today.

## Decisions

- **D1 — dual sink at the app, not journald or host capture.** Journald kills
  requirement 2 and trims by policy; host capture has gap windows; the app
  side satisfies both requirements with one source of truth and no extra
  daemon or container.
- **D2 — opt-in via `LOG_DIR`, default off.** Deployments that do not want a
  file see no behavior change, no new file, no new failure mode.
- **D3 — append-only; the app never truncates, rotates, or deletes.**
  Retention is the requirement; archiving is the operator's move. Deferred
  knobs with no caller today: size-triggered archival rotation (move-aside,
  never delete), a custom filename, and a stdout-suppression knob — the last
  deferred deliberately: its only effect would blind `docker logs` and the
  operations console, reinstating the problem this spec fixes.
- **D4 — failure degrades to stdout-only.** The app's job is the game.
- **D5 — the file is a copy of stdout, not a separate stream.** One handler,
  one MultiWriter; identical lines in both sinks.
- **D6 — the mount type follows the audience.** Local dev binds a
  host-visible directory (`~/snitchlist-logs`) so the file can be watched
  without docker; the house uses a named volume, which needs no host-side
  permissions and is grepped via the established docker-run pattern.

## Files to touch

- `internal/logfile/sink.go` (new): `Open(dir)` opens or creates
  `<dir>/snitchlist.log` with `O_APPEND|O_CREATE|O_WRONLY`, mode 0644, and
  returns a descriptive error when the directory is unwritable.
- `internal/logfile/sink_test.go` (new): pins append-across-reopens (two
  opens, a write from each, both lines present, nothing truncated),
  create-on-missing, and the unwritable-directory error.
- `internal/config/config.go`: `LogDir` from `LOG_DIR` (trimmed, default
  empty).
- `cmd/snitchlist/main.go`: when `LogDir` is set, wrap the existing handler
  over `io.MultiWriter(os.Stdout, file)`; on open failure warn and continue
  stdout-only; record the file path in the startup identity line's vicinity.
- Repo `compose.yaml` (local dev): host bind `${HOME}/snitchlist-logs:/logs`
  plus `LOG_DIR: /logs` in an explicit environment block, so the file is
  visible on the dev machine without docker — the whole point of the dev
  loop. The directory is mode 777 so the runtime user (uid 65532) can write
  on any Docker runtime; on OrbStack the file even maps back to the host
  user, so it is natively readable and writable. The house keeps the named
  volume: there is no host viewer to serve there, and a named volume
  inherits the image's `/logs` ownership without any host-side permission
  dance. Grepping the house volume follows the established `/data` pattern:
  `docker run --rm -v snitchlist_snitchlist-logs:/logs alpine cat
  /logs/snitchlist.log`.
- `Dockerfile`: pre-create `/logs` chowned to 65532 so named volumes start
  writable by the runtime user.
- Operations-repo compose (separate commit at deploy time): the same named
  volume plus `LOG_DIR: /logs`.
- `README.md` environment table and `.env.example`: a `LOG_DIR` row.
- This spec.

## Risks

- **Unbounded growth.** Accepted by design. The operator archives by moving
  the file; a rotation knob is deferred until disk ever demands it.
- **Volume ownership.** The named volume inherits the image's `/logs`
  ownership (uid 65532) at first creation; a volume created before this
  change existed would not exist at all, so there is no legacy case. If a
  future image changes the runtime uid, old volumes would need a chown —
  noted, not a present failure mode.
- **Two instances sharing one `LOG_DIR`.** Per-line atomicity keeps the file
  clean; single-replica is the supported shape. Documented.
- **Disk full.** Writes fail; records are lost while the app is unaffected.
  The open-time warning covers the common case.
- **Nothing retroactive.** Lines written before this change stay lost; the
  20261214 window is not recoverable by any means checked.

## Testing plan

- Unit: the `logfile` package tests above (append-across-reopens is the pin
  that the deploy case cannot stomp the file).
- Gates: `make test` (vet + race) and `make vuln`.
- Local end-to-end: run with `LOG_DIR` set; force-recreate the container;
  assert (a) the file persists and appends across the recreate, (b)
  `docker logs` still shows the stream, (c) with `LOG_DIR` unset no file is
  created and behavior matches today.
- Console check: the operations console's container-log view is unchanged,
  because the stdout path is untouched.

## Out of scope

Centralized or aggregated logging; log shipping; retention policies beyond
"keep everything"; retroactive recovery of windows already lost.