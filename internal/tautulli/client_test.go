package tautulli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHistoryParsing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("cmd") != "get_history" || q.Get("apikey") != "k" ||
			q.Get("start") != "1000" || q.Get("length") != "100" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{
				"result": "success",
				"data": map[string]any{
					"recordsTotal": 250,
					"data": []map[string]any{
						{"rating_key": 88621, "grandparent_rating_key": 0, "media_type": "movie", "date": 1797056293, "user_id": 800003202},
						{"rating_key": 89286, "grandparent_rating_key": 84735, "media_type": "episode", "date": 1797050000, "user_id": 800035924},
						{"rating_key": 88620, "grandparent_rating_key": "", "media_type": "movie", "date": 1797040000, "user_id": 7},
					},
				},
			},
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "k")
	rows, total, err := c.History(context.Background(), 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if total != 250 || len(rows) != 3 {
		t.Fatalf("total=%d rows=%d", total, len(rows))
	}
	if int(rows[0].RatingKey) != 88621 || rows[0].UserID != 800003202 {
		t.Errorf("row = %+v", rows[0])
	}
	if int(rows[1].GrandparentRatingKey) != 84735 {
		t.Errorf("grandparent = %d", rows[1].GrandparentRatingKey)
	}
}

func TestMetadataGUIDsAndTMDBExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cmd") != "get_metadata" || r.URL.Query().Get("rating_key") != "88621" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{
				"result": "success",
				"data":   map[string]any{"guids": []string{"imdb://tt34890576", "tmdb://1400940", "tvdb://362550"}},
			},
		})
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	guids, err := c.MetadataGUIDs(context.Background(), 88621)
	if err != nil {
		t.Fatal(err)
	}
	if TMDBID(guids) != 1400940 {
		t.Errorf("tmdb = %d", TMDBID(guids))
	}
	if TMDBID([]string{"plex://movie/x"}) != 0 {
		t.Error("missing tmdb guid should be 0")
	}
}

func TestHistoryError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{"result": "error", "message": "nope"},
		})
	}))
	defer srv.Close()
	if _, _, err := New(srv.URL, "k").History(context.Background(), 0, 10); err == nil {
		t.Error("want error on result=error")
	}
}

func TestErrorsDoNotLeakAPIKey(t *testing.T) {
	// Point at a closed port so the request fails with the URL in the error.
	c := New("http://127.0.0.1:1", "SUPERSECRETKEY")
	_, _, err := c.History(context.Background(), 0, 10)
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "SUPERSECRETKEY") {
		t.Errorf("error leaks API key: %v", err)
	}
	if !strings.Contains(err.Error(), "apikey=%2A%2A%2A") && !strings.Contains(err.Error(), "apikey=***") {
		t.Errorf("error should redact apikey: %v", err)
	}
}

func TestRedactSecrets(t *testing.T) {
	got := redactSecrets("https://x/api/v2?apikey=abc&cmd=get_history")
	if strings.Contains(got, "abc") || !strings.Contains(got, "apikey=%2A%2A%2A") {
		t.Errorf("redact = %s", got)
	}
	if !strings.Contains(got, "cmd=get_history") {
		t.Errorf("redact should keep non-secret params: %s", got)
	}
}

// Live Tautulli sends absent numbers as "" (1,974 of 7,766 history rows had
// "year": "" when checked 2026-12-23). A strict int field fails the whole
// page, so year and parent_media_index must decode "", numbers, and numeric
// strings (spec 20261223-watch-sync-completeness §17.1 C0).
func TestHistoryToleratesEmptyStringNumbers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"response": map[string]any{
				"result": "success",
				"data": map[string]any{
					"recordsTotal": 3,
					"data": []map[string]any{
						{"rating_key": 1, "grandparent_rating_key": "", "media_type": "movie",
							"title": "A Made-Up Movie", "year": 2025, "parent_media_index": "",
							"originally_available_at": "2025-11-14"},
						{"rating_key": 2, "parent_rating_key": 3, "grandparent_rating_key": 4,
							"media_type": "episode", "title": "Pilot", "year": "",
							"grandparent_title": "A Made-Up Show", "parent_title": "Season 2",
							"parent_media_index": 2, "originally_available_at": "2019-03-01"},
						{"rating_key": 5, "grandparent_rating_key": "", "media_type": "movie",
							"year": "1999", "parent_media_index": nil},
					},
				},
			},
		})
	}))
	defer srv.Close()
	rows, _, err := New(srv.URL, "k").History(context.Background(), 0, 10)
	if err != nil {
		t.Fatalf("history with empty-string numbers must decode: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if rows[0].Year != 2025 || rows[0].ParentMediaIndex != 0 || rows[0].OriginallyAvailableAt != "2025-11-14" {
		t.Errorf("movie row = %+v", rows[0])
	}
	if rows[1].Year != 0 || rows[1].ParentMediaIndex != 2 || rows[1].ParentTitle != "Season 2" ||
		rows[1].GrandparentTitle != "A Made-Up Show" {
		t.Errorf("episode row = %+v", rows[1])
	}
	if rows[2].Year != 1999 {
		t.Errorf("numeric-string year = %d, want 1999", rows[2].Year)
	}
}
