# Reveal state cues, responsive layout, and question-type chips

Date: 2026-12-14
Status: PROPOSED — awaiting approval
Supersedes: nothing; extends the reveal/recap vocabulary established in
`20261214-count-and-head-to-head-questions.md` and the freshness/reveal
rules in `20261213-freshness-and-spoilers.md`.

## Problem statement

Three connected playtest observations from 20261214:

1. **Right/wrong is too quiet.** A playtester did not pick up quickly
   whether a question was answered correctly. Today the reveal says so in
   one heading (`🎉 Correct!` / `❌ Not quite.`) with a small colour
   class; everything else on the card looks identical either way.
2. **Desktop real estate is unused.** The app is phone-first and the phone
   layout is good enough, but on a computer everything stays in a 30rem
   column. The ask is not a redesign — it is for the same templates to use
   more of the screen where there is room, without multiplying templates.
3. **Question-type chips appear only in the recap.** Players meet the
   vocabulary (Seen / Unseen / Which? / Requested? / Matchup? / How many?)
   for the first time on the wrap-up slide, after the game, when it no
   longer helps. Showing the chip on the question itself makes the recap
   feel like a continuation of something familiar.

## Research notes (colour and accessibility)

Web sources were fetch-blocked during research (W3C and NN/g returned
403/404), so this section cites standards from established knowledge and
records locally computed numbers instead of links:

- **WCAG 2.1 SC 1.4.1 "Use of Color"** — colour must never be the only
  channel conveying meaning; a text, icon, or positional cue must carry it
  too. The reveal already has an icon and words; this spec makes colour a
  reinforcement, never the carrier.
- **WCAG 2.1 SC 1.4.11 "Non-text Contrast"** — meaningful non-text
  indicators need ≥ 3:1 contrast against their background. Both candidate
  accent borders clear it comfortably (computed below).
- **Colour-vision deficiency** — red–green deficiency (deuteran/protan)
  affects roughly 8% of men and 0.5% of women; under it, red and green
  converge toward similar hues. The reliable remaining axis is
  **lightness**: two states that differ strongly in luminance stay
  distinguishable in grayscale, under CVD, and on a bad screen.
- **Grayscale check** — the chosen palette (computed with the WCAG relative
  luminance formula):

  | surface | hex | luminance |
  |---|---|---|
  | correct wash | `#2f6b3f` | 0.115 |
  | wrong wash | `#171012` | 0.006 |
  | page background | `#111111` | 0.006 |
  | card (unchanged) | `#1c1c1e` | 0.012 |

  The correct panel is ~19× the luminance of the wrong panel: it visibly
  *lights up*, while the wrong panel sinks toward the page background —
  "brighter and darker", exactly the instinct from playtest feedback, and
  separable with zero hue information.
- **Text contrast on the new washes** — correct header `#7ee2a0` on
  `#2f6b3f` = 4.0:1 (passes the 3:1 large/bold-text threshold; headers are
  bold ≥ 1.3rem). Wrong header `#ff9a9a` on `#171012` = 9.2:1; body text
  `#c9d1d9` on the wrong wash = 12.2:1. All pass.
- **Accent borders vs page background** — `#3fb950` ≈ 7.6:1 and
  `#f85149` ≈ 5.6:1, above the 3:1 non-text threshold.

## Decisions

### Visual state cues (reveal)

- **V1 — Lightness polarity, hue as reinforcement.** A correct reveal's
  card takes a brighter green wash (`#2f6b3f`) with a 3px `#3fb950` border;
  a wrong reveal's card takes a near-black maroon wash (`#171012`) with a
  3px `#f85149` border. Hue distinguishes for trichromatic eyes;
  lightness and the 3px border ring distinguish for everyone else.
- **V2 — Redundant channels always present.** Icon (🎉/), the words
  "Correct!"/"Not quite.", the wash, and the border all state the same
  fact. Removing any one channel leaves the meaning intact (SC 1.4.1).
- **V3 — The bonus card gets the same treatment.** Its correct/wrong
  variants carry the same wash/border pair so a round reads as one verdict.
- **V4 — No motion, no size change.** The cue is static paint only; the
  layout does not jump between states.
- **V5 — The verdict emoji is a first-class element, drawn big.** The
  🎉 / ❌ emoji render at ≥ 2.2rem beside the heading words instead of
  inline at body size (bonus card's 🎁 likewise steps up). Size is a
  channel that survives every color situation: even in grayscale, at a
  glance, or with low vision, the verdict block reads as one loud object
  rather than a line of text. Emojis elsewhere keep their current size;
  this applies to the verdict and bonus headers only.

### Responsive layout

- **R1 — One shared stylesheet, additive.** New `/static/app.css`, linked
  *after* each full-page template's inline `<style>` so it wins ties
  without rewriting existing rules. No template is duplicated per screen
  size; fragments swapped by HTMX inherit the shell page's stylesheet.
- **R2 — Container widens on roomy screens.** `.wrap` stays 30rem on
  phones; at ≥ 60rem the play shell widens to 44rem and recap/leaderboard
  pages to 60rem (two-column content below, R3).
- **R3 — Desktop density where it earns space.** At ≥ 40rem: round option
  buttons lay out two-up; the reveal becomes a row (poster left, facts
  right). At ≥ 60rem the recap sits question-log and achievements
  side-by-side. Below those breakpoints nothing changes from today.
- **R4 — Two breakpoints, no more.** 40rem and 60rem. No container-query
  machinery, no per-device templates, no new CSS framework.

### Question-type chips on the questions

- **C1 — The chip travels with the question.** Every round fragment shows
  its type chip next to the prompt, and the reveal repeats it above the
  verdict heading. The recap keeps its chips unchanged — same classes,
  same labels, now familiar from the round itself.
- **C2 — Player-facing labels only.** Chips render the existing
  player-facing type names (Seen, Unseen, Which?, Requested?, Matchup?,
  How many?, plus the bonus labels); the slug stays an internal CSS class
  name, per the standing language rule.
- **C3 — Bonus cards carry their chip too.** A bonus about other titles or
  counts is labelled the same way it will appear in the recap, so the
  wrap-up introduces nothing new.

## Files to touch

- `internal/web/static/app.css` (new): layout tokens, breakpoints, chip
  styles moved out of `recap.html`, state-wash classes.
- `internal/web/templates/play.html`, `recap.html`, `leaderboard.html`:
  `<link>` the stylesheet; recap/leaderboard get a wide page class.
- `internal/web/templates/reveal.html`, `bonus-result.html`: state classes
  + chip markup + enlarged verdict emoji.
- `internal/web/templates/round-*.html`: chip next to the prompt;
  option-grid class.
- `internal/game/game.go`: pass the chip label/slug into round and reveal
  data (the label already exists for the recap; this is plumbing, not a
  new concept).
- `internal/web/*_test.go`: assert chip presence on round/reveal and the
  state classes on correct/wrong reveals.

## Risks

- **Specificity tangles.** Inline per-template styles and the new sheet
  could fight; mitigated by load order (sheet after styles) and by moving
  chip rules wholesale rather than copying them.
- **Two-up options on narrow desktops.** 40rem is tested as the floor; if
  long title names wrap badly at 2-up, fall back to 1-up until 52rem.
- **Reveal row layout on short posters.** Poster column caps at 40% width
  so tall artwork cannot stretch the card.

## Testing plan

- `make test` and `make vuln` green.
- Browser integration (Chrome via the MCP browser server): screenshots of
  round, reveal-correct, reveal-wrong, and recap at 390px, 768px, and
  1440px widths; confirm mobile matches today's layout pixel-for-pixel in
  spirit and desktop uses the width.
- Grayscale sanity: convert the two reveal screenshots to gray and confirm
  the states remain distinguishable (the luminance table above predicts
  yes; the screenshots are the check).
- Owner playtest on phone and desktop before merge.

## Version

Minor bump to **v0.19.0** at merge (new player-facing behaviour, no schema
change).