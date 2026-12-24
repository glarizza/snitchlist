// Package tautulli is a minimal client for the Tautulli API v2, scoped to
// what the watch-stats sync needs: history paging and item metadata GUIDs.
package tautulli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client talks to a Tautulli instance with an API key.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		// Short per-request timeout: pages through the CF tunnel should not
		// hang for minutes (playtest infra note, 2026-12-11). Failed pages
		// are retried once by the syncer and re-attempted on the next tick.
		HTTP: &http.Client{Timeout: 20 * time.Second},
	}
}

// redactSecrets removes query-parameter secrets from a URL for safe logging.
func redactSecrets(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<unparseable-url>"
	}
	q := u.Query()
	for _, k := range []string{"apikey", "token", "X-Plex-Token"} {
		if q.Has(k) {
			q.Set(k, "***")
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// scrubError renders an http error without leaking query secrets.
func scrubError(err error, reqURL *url.URL) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s %s: %w", ue.Op, redactSecrets(ue.URL), ue.Err)
	}
	return fmt.Errorf("%s %s: %w", http.MethodGet, redactSecrets(reqURL.String()), err)
}

// parseFlex decodes a JSON number that Tautulli may send as a number, a
// numeric string, "" or null (the last two mean absent → 0).
func parseFlex(data []byte, typ string) (int, error) {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s: %q", typ, s)
	}
	return n, nil
}

// FlexKey is a Plex rating key that Tautulli may send as a number or as an
// empty/numeric string ("" for movies' grandparent key).
type FlexKey int

func (k *FlexKey) UnmarshalJSON(data []byte) error {
	n, err := parseFlex(data, "FlexKey")
	*k = FlexKey(n)
	return err
}

// FlexInt is a plain number with the same tolerance as FlexKey. Live
// Tautulli sends "year": "" on about a quarter of history rows; a strict
// int would fail the whole page (spec 20261223-watch-sync-completeness
// §17.1 C0).
type FlexInt int

func (n *FlexInt) UnmarshalJSON(data []byte) error {
	v, err := parseFlex(data, "FlexInt")
	*n = FlexInt(v)
	return err
}

// HistoryRow is one play event (fields we rely on).

type HistoryRow struct {
	RatingKey            FlexKey `json:"rating_key"`
	ParentRatingKey      FlexKey `json:"parent_rating_key"`      // episodes: the season
	GrandparentRatingKey FlexKey `json:"grandparent_rating_key"` // episodes: the show
	MediaType            string  `json:"media_type"`             // movie | episode | tv ...
	Date                 int64   `json:"date"`                   // epoch seconds
	UserID               int64   `json:"user_id"`                // Plex user id
	// Denormalized-at-play-time titles/year. Tautulli keeps these on the history
	// row even after the Plex item is deleted, so orphan-recovery can still
	// identify what was watched (spec 20261223-watch-sync-completeness §16).
	Title            string  `json:"title"`
	Year             FlexInt `json:"year"`              // "" when unknown
	GrandparentTitle string  `json:"grandparent_title"` // episodes: the show title
	ParentTitle      string  `json:"parent_title"`      // episodes: the season title
	// ParentMediaIndex is the season number for episodes (0 = specials, ""
	// for movies). Cross-checks ParentTitle when season metadata is gone.
	ParentMediaIndex FlexInt `json:"parent_media_index"`
	// OriginallyAvailableAt is the air/release date ("YYYY-MM-DD"), the
	// fallback when Year is "".
	OriginallyAvailableAt string `json:"originally_available_at"`
}

type historyPage struct {
	Response struct {
		Result string `json:"result"`
		Data   struct {
			RecordsTotal int          `json:"recordsTotal"`
			Data         []HistoryRow `json:"data"`
		} `json:"data"`
	} `json:"response"`
}

// History returns one page of watch history, newest first.
func (c *Client) History(ctx context.Context, start, length int) ([]HistoryRow, int, error) {
	q := url.Values{
		"apikey": {c.APIKey},
		"cmd":    {"get_history"},
		"start":  {strconv.Itoa(start)},
		"length": {strconv.Itoa(length)},
	}
	var p historyPage
	if err := c.get(ctx, q, &p); err != nil {
		return nil, 0, err
	}
	if p.Response.Result != "success" {
		return nil, 0, fmt.Errorf("tautulli get_history: %s", p.Response.Result)
	}
	return p.Response.Data.Data, p.Response.Data.RecordsTotal, nil
}

// MetadataGUIDs returns the GUID list for a Plex rating key, e.g.
// ["imdb://tt0113497", "tmdb://278"]. Empty string entries ignored.
func (c *Client) MetadataGUIDs(ctx context.Context, ratingKey int) ([]string, error) {
	q := url.Values{
		"apikey":     {c.APIKey},
		"cmd":        {"get_metadata"},
		"rating_key": {strconv.Itoa(ratingKey)},
	}
	var resp struct {
		Response struct {
			Result string `json:"result"`
			Data   struct {
				GUIDs []string `json:"guids"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := c.get(ctx, q, &resp); err != nil {
		return nil, err
	}
	if resp.Response.Result != "success" {
		return nil, fmt.Errorf("tautulli get_metadata: %s", resp.Response.Result)
	}
	return resp.Response.Data.GUIDs, nil
}

// SeasonInfo returns the title and media type for a Plex rating key.
// For seasons the title reads "Season N" (Tautulli's convention); the
// caller parses the number. Verified against the live instance 2026-12-12.
func (c *Client) SeasonInfo(ctx context.Context, ratingKey int) (title, mediaType string, err error) {
	q := url.Values{
		"apikey":     {c.APIKey},
		"cmd":        {"get_metadata"},
		"rating_key": {strconv.Itoa(ratingKey)},
	}
	var resp struct {
		Response struct {
			Result string `json:"result"`
			Data   struct {
				Title     string `json:"title"`
				MediaType string `json:"media_type"`
			} `json:"data"`
		} `json:"response"`
	}
	if err := c.get(ctx, q, &resp); err != nil {
		return "", "", err
	}
	if resp.Response.Result != "success" {
		return "", "", fmt.Errorf("tautulli get_metadata: %s", resp.Response.Result)
	}
	return resp.Response.Data.Title, resp.Response.Data.MediaType, nil
}

// TMDBID extracts the TMDB id from a GUID list; 0 when absent.
func TMDBID(guids []string) int {
	for _, g := range guids {
		if rest, ok := strings.CutPrefix(g, "tmdb://"); ok {
			if n, err := strconv.Atoi(rest); err == nil {
				return n
			}
		}
	}
	return 0
}

func (c *Client) get(ctx context.Context, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/api/v2?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return scrubError(err, req.URL)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return scrubError(err, req.URL)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tautulli: %s", resp.Status)
	}
	return json.Unmarshal(body, out)
}
