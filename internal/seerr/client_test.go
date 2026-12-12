package seerr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientSendsAPIKeyAndParsesUsers(t *testing.T) {
	var gotKey, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Api-Key")
		gotAccept = r.Header.Get("Accept")
		if r.URL.Path != "/api/v1/user" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.URL.Query().Get("take") != "100" || r.URL.Query().Get("skip") != "100" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"pageInfo": map[string]any{"pages": 2, "pageSize": 100, "results": 1, "page": 2, "totalResults": 150},
			"results": []map[string]any{{
				"id": 7, "plexId": 123, "displayName": "Player One",
				"email": "p1@example.com", "permissions": 20, "requestCount": 42,
			}},
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "secret")
	p, err := c.ListUsers(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "secret" || gotAccept != "application/json" {
		t.Errorf("headers: key=%q accept=%q", gotKey, gotAccept)
	}
	if p.PageInfo.Pages != 2 || len(p.Results) != 1 {
		t.Fatalf("page = %+v", p.PageInfo)
	}
	u := p.Results[0]
	if u.ID != 7 || u.PlexID != 123 || u.DisplayName != "Player One" || u.RequestCount != 42 {
		t.Errorf("user = %+v", u)
	}
	if !u.IsAdmin() { // 20 = 16|4 → admin bit set
		t.Errorf("IsAdmin false for permissions=%d", u.Permissions)
	}
}

func TestClientNonAdmin(t *testing.T) {
	u := User{Permissions: 15}
	if u.IsAdmin() {
		t.Error("permissions 15 should not be admin")
	}
}

func TestClientErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(strings.Repeat("x", 500)))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "k").ListRequests(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("want 500 error, got %v", err)
	}
}

func TestRequestPaginationQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("filter") != "all" || q.Get("sort") != "added" || q.Get("skip") != "0" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		w.Write([]byte(`{"pageInfo":{"pages":1},"results":[]}`))
	}))
	defer srv.Close()
	if _, err := New(srv.URL, "k").ListRequests(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
}

func TestFlexTime(t *testing.T) {
	type reqWrap struct {
		R Request `json:"r"`
	}
	epochSec := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC).Unix()
	cases := []struct {
		in   string
		want time.Time
	}{
		{fmt.Sprintf(`{"r":{"createdAt":%d}}`, epochSec), time.Unix(epochSec, 0)},
		{fmt.Sprintf(`{"r":{"createdAt":%d}}`, epochSec*1000), time.UnixMilli(epochSec * 1000)}, // epoch millis
		{`{"r":{"createdAt":"2026-03-15T12:00:00Z"}}`, time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)},
		{`{"r":{"createdAt":"2026-03-15T12:00:00.123Z"}}`, time.Date(2026, 3, 15, 12, 0, 0, 123000000, time.UTC)},
	}
	for _, tc := range cases {
		var w reqWrap
		if err := json.Unmarshal([]byte(tc.in), &w); err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if !w.R.CreatedAt.Time().Equal(tc.want) {
			t.Errorf("%s: got %v want %v", tc.in, w.R.CreatedAt.Time(), tc.want)
		}
	}
	// epochSec sanity: 1742040000 == 2026-03-15T12:00:00Z? verify with the same formula
	if time.Unix(epochSec, 0).UTC().Year() != 2026 {
		t.Fatal("test fixture epoch wrong")
	}
}

func TestFlexTimeBad(t *testing.T) {
	var w struct{ R Request }
	if err := json.Unmarshal([]byte(`{"R":{"createdAt":"not-a-time"}}`), &w); err == nil {
		t.Error("want error for unparseable createdAt")
	}
}
