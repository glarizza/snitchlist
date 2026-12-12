// Package plexauth implements the Plex PIN login flow
// (design doc §5.2). It sits behind the Service interface so the newer
// JWT/Ed25519 PIN flow can replace it later without touching callers.
package plexauth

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

// ProductName is sent to Plex and shown to the user during authorization.
const ProductName = "Guess Who (Seerr)"

// User is the identity Plex returns after a successful PIN authorization.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Thumb    string `json:"thumb"`
}

// Pin is a created PIN pair.
type Pin struct {
	ID   int64  `json:"id"`
	Code string `json:"code"`
}

// PinStatus describes where a PIN stands.
type PinStatus int

const (
	PinPending PinStatus = iota
	PinAuthorized
	PinExpired
)

// Service is the contract the web layer depends on.
type Service interface {
	CreatePin(ctx context.Context) (Pin, error)
	// PinToken checks a PIN once. Callers poll (the HTTP flow uses an
	// auto-refreshing interstitial) rather than blocking for 5 minutes.
	PinToken(ctx context.Context, pinID int64) (token string, status PinStatus, err error)
	User(ctx context.Context, token string) (User, error)
}

// HTTPService talks to plex.tv.
type HTTPService struct {
	BaseURL          string // https://plex.tv by default
	ClientIdentifier string // stable per-install UUID
	HTTP             *http.Client
}

func NewHTTPService(clientIdentifier string) *HTTPService {
	return &HTTPService{
		BaseURL:          "https://plex.tv",
		ClientIdentifier: clientIdentifier,
		HTTP:             &http.Client{Timeout: 15 * time.Second},
	}
}

type pinResponse struct {
	ID        int64  `json:"id"`
	Code      string `json:"code"`
	AuthToken string `json:"authToken"`
	ExpiresAt string `json:"expiresAt"`
	Trayed    bool   `json:"-"`
}

func (s *HTTPService) do(ctx context.Context, method, path string, headers map[string]string, body io.Reader) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.BaseURL, "/")+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Product", ProductName)
	req.Header.Set("X-Plex-Client-Identifier", s.ClientIdentifier)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil, err
	}
	return resp, data, nil
}

// CreatePin creates a strong PIN on plex.tv.
func (s *HTTPService) CreatePin(ctx context.Context) (Pin, error) {
	resp, data, err := s.do(ctx, http.MethodPost, "/api/v2/pins?strong=true", nil, strings.NewReader(url.Values{}.Encode()))
	if err != nil {
		return Pin{}, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return Pin{}, fmt.Errorf("plex create pin: %s", resp.Status)
	}
	var pr pinResponse
	if err := json.Unmarshal(data, &pr); err != nil {
		return Pin{}, fmt.Errorf("plex create pin: decode: %w", err)
	}
	if pr.ID == 0 || pr.Code == "" {
		return Pin{}, fmt.Errorf("plex create pin: empty response")
	}
	return Pin{ID: pr.ID, Code: pr.Code}, nil
}

// PinToken checks the PIN once; authToken non-null means authorized.
func (s *HTTPService) PinToken(ctx context.Context, pinID int64) (string, PinStatus, error) {
	resp, data, err := s.do(ctx, http.MethodGet, "/api/v2/pins/"+strconv.FormatInt(pinID, 10), nil, nil)
	if err != nil {
		return "", PinPending, err
	}
	switch resp.StatusCode {
	case http.StatusAccepted: // still pending
		return "", PinPending, nil
	case http.StatusNotFound, http.StatusGone:
		return "", PinExpired, nil
	case http.StatusOK:
	default:
		return "", PinPending, fmt.Errorf("plex pin check: %s", resp.Status)
	}
	var pr pinResponse
	if err := json.Unmarshal(data, &pr); err != nil {
		return "", PinPending, fmt.Errorf("plex pin check: decode: %w", err)
	}
	if pr.AuthToken == "" {
		return "", PinPending, nil
	}
	return pr.AuthToken, PinAuthorized, nil
}

// User looks up the Plex identity for a token. The token is used once for
// this call and never stored (design doc D7).
func (s *HTTPService) User(ctx context.Context, token string) (User, error) {
	resp, data, err := s.do(ctx, http.MethodGet, "/api/v2/user",
		map[string]string{"X-Plex-Token": token}, nil)
	if err != nil {
		return User{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return User{}, fmt.Errorf("plex user: %s", resp.Status)
	}
	var u User
	if err := json.Unmarshal(data, &u); err != nil {
		return User{}, fmt.Errorf("plex user: decode: %w", err)
	}
	if u.ID == 0 {
		return User{}, fmt.Errorf("plex user: empty response")
	}
	return u, nil
}

// AuthURL builds the app.plex.tv authorization URL for a PIN.
func AuthURL(clientIdentifier, appURL string, pin Pin) string {
	forward := appURL + "/auth/callback?pin=" + strconv.FormatInt(pin.ID, 10)
	q := url.Values{}
	q.Set("clientID", clientIdentifier)
	q.Set("code", pin.Code)
	q.Set("context[device][product]", ProductName)
	q.Set("forwardUrl", forward)
	return "https://app.plex.tv/auth#?" + q.Encode()
}
