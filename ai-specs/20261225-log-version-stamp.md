# Log version stamp: version + commit on every log line

Status: **APPROVED by owner 2026-12-25**, after a design exchange in which
the owner asked whether the running Snitchlist version belongs in the log
JSON ("for certain"), whether branch/commit are needed ("I don't think we
need the branch or git commit"), and whether a commit ref is worth it
("whatcha think?"). Recommendation accepted: **version always, commit as
cheap insurance, branch omitted.** Verbatim go-ahead: "Yep, let's go ahead
and implement that."

## Problem statement

Access/app log lines carry no build identity, so a Loki error cannot be
tied to the binary that emitted it. The fix-verification workflow ("errors
stop crossing the version boundary once the fix ships") needs the version
on the line itself.

## Approach

- **Access lines**: the logging middleware adds `version` and `commit` to
  every request record. Done at the middleware (not the logger) so both
  sinks carry it: the dedicated access file and the app-log fallback when
  no sink is active.
- **App lines**: `cmd/snitchlist/main.go` stamps both app-logger
  constructions with `version.LogStamp()` via `slog.Logger.With`, covering
  stdout, the durable file sink, and the startup identity line.
- **Field shape**: `"version":"0.23.1"`, `"commit":"c501e65"`. Unstamped
  source builds honestly report the sentinels (`dev` / `unknown`), matching
  the Dockerfile/Makefile stamp discipline.
- **Loki side**: parsed in-query with `| json`, never promoted to a label
  (cardinality rule shared with ip/path/user). A dashboard "errors by
  version" panel is a possible follow-up, separate decision.
- **Branch deliberately omitted**: prod is always main/tag; branch names in
  shipped logs are noise. Commit kept because it is the unambiguous build
  identity when a version string is reused or a build is local/dev.

## Files to touch

- `internal/version/version.go` — `LogStamp()`.
- `cmd/snitchlist/main.go` — stamp both app-logger constructions.
- `internal/web/logging.go` — version/commit on the access record args.
- `internal/web/auth_test.go` — `TestRequestLogCarriesVersionStamp`.
- `internal/version/logstamp_test.go` — `TestLogStamp`.

## Testing plan

`make test` + staticcheck + gofmt; new pins above; then local container
rebuild (`make dev`) and owner playtest of a real access.log line before
any PR, per the repo workflow rule.

## Rollout

branch → local container → owner playtest → PR → merge → version bump +
release-dispatch → deploy.