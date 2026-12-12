// Package seerr is a typed client for the Seerr /api/v1 API
// (compatible with Overseerr and Jellyseerr).
package seerr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// PermissionAdmin is the Seerr permissions bitmask bit for administrators.
	PermissionAdmin = 16
	pageSize        = 100
)

// Client talks to a Seerr instance with an admin API key.
type Client struct {
	BaseURL string // e.g. http://seerr:5055
	APIKey  string
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// PageInfo matches Seerr's paginated envelope.
type PageInfo struct {
	Pages        int `json:"pages"`
	PageSize     int `json:"pageSize"`
	Results      int `json:"results"`
	Page         int `json:"page"`
	TotalResults int `json:"totalResults"`
}

// User is a Seerr user.
type User struct {
	ID           int    `json:"id"`
	PlexID       int64  `json:"plexId"`
	PlexUsername string `json:"plexUsername"`
	DisplayName  string `json:"displayName"`
	Email        string `json:"email"`
	Avatar       string `json:"avatar"`
	Permissions  int    `json:"permissions"`
	RequestCount int    `json:"requestCount"`
}

// IsAdmin reports whether the user has the Seerr admin permission bit.
func (u User) IsAdmin() bool { return u.Permissions&PermissionAdmin != 0 }

// MediaRef is the media reference embedded in a request.
type MediaRef struct {
	TMDBID    int    `json:"tmdbId"`
	MediaType string `json:"mediaType"`
}

// RequesterRef is the requestedBy reference embedded in a request.
type RequesterRef struct {
	ID int `json:"id"`
}

// Request is a Seerr request. CreatedAt is stored as the raw epoch value or
// RFC3339 string; use CreatedTime to get a time.Time.
type Request struct {
	ID          int          `json:"id"`
	Status      int          `json:"status"`
	Is4K        bool         `json:"is4k"`
	CreatedAt   flexTime     `json:"createdAt"`
	Type        string       `json:"type"`
	Media       MediaRef     `json:"media"`
	RequestedBy RequesterRef `json:"requestedBy"`
}

// flexTime accepts either an epoch (number, seconds or milliseconds) or an
// RFC3339 / RFC3339nano string.
type flexTime time.Time

func (f *flexTime) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		*f = flexTime(time.Time{})
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		// Heuristic: values beyond ~year 5138 in seconds are milliseconds.
		t := time.Unix(n, 0)
		if n > 1e12 {
			t = time.UnixMilli(n)
		}
		*f = flexTime(t)
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			*f = flexTime(t)
			return nil
		}
	}
	return fmt.Errorf("flexTime: unparseable %q", s)
}

func (f flexTime) Time() time.Time { return time.Time(f) }

// CreditPerson is one TMDB credit entry (cast or crew).
type CreditPerson struct {
	Name  string `json:"name"`
	Order int    `json:"order"`
	Job   string `json:"job"`
}

// CreditBlock is the TMDB credits object on movie/TV details.
type CreditBlock struct {
	Cast []CreditPerson `json:"cast"`
	Crew []CreditPerson `json:"crew"`
}

// MovieDetail is the fields we rely on from GET /movie/{id}.
type MovieDetail struct {
	Title       string      `json:"title"`
	ReleaseDate string      `json:"releaseDate"`
	PosterPath  string      `json:"posterPath"`
	Overview    string      `json:"overview"`
	Credits     CreditBlock `json:"credits"`
	Genres      []Genre     `json:"genres"`
}

// TVDetail is the fields we rely on from GET /tv/{id}.
type TVDetail struct {
	Name         string      `json:"name"`
	FirstAirDate string      `json:"firstAirDate"`
	PosterPath   string      `json:"posterPath"`
	Overview     string      `json:"overview"`
	Credits      CreditBlock `json:"credits"`
	CreatedBy    []struct {
		Name string `json:"name"`
	} `json:"createdBy"`
	Genres []Genre `json:"genres"`
}

// Genre is a TMDB genre.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type page[T any] struct {
	PageInfo PageInfo `json:"pageInfo"`
	Results  []T      `json:"results"`
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.BaseURL + "/api/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", c.APIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("seerr %s %s: %s: %s", http.MethodGet, path, resp.Status, truncate(string(body), 200))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("seerr %s: decode: %w", path, err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// ListUsers returns one page of users (1-based page number).
func (c *Client) ListUsers(ctx context.Context, pageNum int) (page[User], error) {
	var p page[User]
	q := url.Values{"take": {strconv.Itoa(pageSize)}, "skip": {strconv.Itoa((pageNum - 1) * pageSize)}}
	err := c.get(ctx, "/user", q, &p)
	return p, err
}

// ListRequests returns one page of requests, newest first (1-based page).
func (c *Client) ListRequests(ctx context.Context, pageNum int) (page[Request], error) {
	var p page[Request]
	q := url.Values{
		"take":   {strconv.Itoa(pageSize)},
		"skip":   {strconv.Itoa((pageNum - 1) * pageSize)},
		"filter": {"all"},
		"sort":   {"added"},
	}
	err := c.get(ctx, "/request", q, &p)
	return p, err
}

// Movie fetches movie metadata.
func (c *Client) Movie(ctx context.Context, tmdbID int) (MovieDetail, error) {
	var m MovieDetail
	err := c.get(ctx, "/movie/"+strconv.Itoa(tmdbID), nil, &m)
	return m, err
}

// TV fetches TV metadata.
func (c *Client) TV(ctx context.Context, tmdbID int) (TVDetail, error) {
	var v TVDetail
	err := c.get(ctx, "/tv/"+strconv.Itoa(tmdbID), nil, &v)
	return v, err
}
