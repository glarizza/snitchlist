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
