# Fixture capture — where the maintainer drops the Seerr data

Recorded API responses from the live Seerr instance, used as test fixtures
(design doc §13). Tests replay these; nothing here is fetched live in CI.

## How to fill this in

The API key goes in `~/src/snitchlist/.env` (`SEERR_API_KEY=...`) —
that file is gitignored. Once it's there, the capture can be run by the agent
or by hand:

    BASE="${SEERR_URL}/api/v1"
    H1="X-Api-Key: ${SEERR_API_KEY}"
    H2="Accept: application/json"

    # 1. Users (page through until pageInfo.pages is reached)
    curl -s -H "$H1" -H "$H2" "$BASE/user?take=100&skip=0"  > testdata/seerr/users-page-1.json
    curl -s -H "$H1" -H "$H2" "$BASE/user?take=100&skip=100" > testdata/seerr/users-page-2.json

    # 2. Requests (newest first)
    curl -s -H "$H1" -H "$H2" "$BASE/request?take=100&skip=0&filter=all&sort=added" \
      > testdata/seerr/requests-page-1.json

    # 3. Metadata samples — pick a few real tmdbIds from requests-page-1.json
    curl -s -H "$H1" -H "$H2" "$BASE/movie/<tmdbId>" > testdata/seerr/movie-<tmdbId>.json
    curl -s -H "$H1" -H "$H2" "$BASE/tv/<tmdbId>"    > testdata/seerr/tv-<tmdbId>.json

## Scrub before committing (design doc §13)

Personal data must be removed before these files land in git:
emails, avatars (URLs are fine to keep if they don't identify people), and
`plexUsername` if it differs from `displayName`. Display names and Plex IDs
can stay if the maintainer is comfortable. This repo is public, so treat every
fixture as readable by strangers: when in doubt, scrub. Fake names
(`Player One`, `Player Two`) still exercise every code path.

## Expected files

| File | Contents |
|---|---|
| `users-page-*.json` | `{ pageInfo: {...}, results: [ ... ] }` — one file per page |
| `requests-page-*.json` | same shape, `filter=all&sort=added` |
| `movie-<tmdbId>.json` | `GET /movie/{id}` response |
| `tv-<tmdbId>.json` | `GET /tv/{id}` response |

Ideally include at least one declined request (status 3), one movie and one
TV request with multiple requesters, and one request from a user who never
logs in — so the fixture set exercises eligibility edge cases later.