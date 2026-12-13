package plexauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCreatePinSendsHeadersAndParses(t *testing.T) {
	var gotProduct, gotClient, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProduct = r.Header.Get("X-Plex-Product")
		gotClient = r.Header.Get("X-Plex-Client-Identifier")
		gotAccept = r.Header.Get("Accept")
		if r.URL.Path != "/api/v2/pins" || r.URL.Query().Get("strong") != "true" {
			t.Errorf("path/query = %s %s", r.URL.Path, r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id": 42, "code": "ABCD", "authToken": null}`))
	}))
	defer srv.Close()

	svc := NewHTTPService("client-uuid")
	svc.BaseURL = srv.URL
	pin, err := svc.CreatePin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pin.ID != 42 || pin.Code != "ABCD" {
		t.Errorf("pin = %+v", pin)
	}
	if gotProduct != ProductName || gotClient != "client-uuid" || gotAccept != "application/json" {
		t.Errorf("headers: product=%q client=%q accept=%q", gotProduct, gotClient, gotAccept)
	}
}

func TestPinTokenStates(t *testing.T) {
	var checks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := checks.Add(1)
		switch {
		case n == 1:
			w.WriteHeader(http.StatusAccepted) // pending
		case n == 2:
			w.Write([]byte(`{"id": 42, "code": "ABCD", "authToken": null}`))
		default:
			w.Write([]byte(`{"id": 42, "code": "ABCD", "authToken": "tok123"}`))
		}
	}))
	defer srv.Close()
	svc := NewHTTPService("c")
	svc.BaseURL = srv.URL

	if _, st, err := svc.PinToken(context.Background(), 42); err != nil || st != PinPending {
		t.Errorf("check1 = %v %v", st, err)
	}
	if _, st, err := svc.PinToken(context.Background(), 42); err != nil || st != PinPending {
		t.Errorf("check2 = %v %v", st, err)
	}
	tok, st, err := svc.PinToken(context.Background(), 42)
	if err != nil || st != PinAuthorized || tok != "tok123" {
		t.Errorf("check3 = %q %v %v", tok, st, err)
	}
}

func TestPinTokenExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()
	svc := NewHTTPService("c")
	svc.BaseURL = srv.URL
	if _, st, err := svc.PinToken(context.Background(), 42); err != nil || st != PinExpired {
		t.Errorf("= %v %v, want expired", st, err)
	}
}

func TestUserLookupUsesTokenHeader(t *testing.T) {
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Plex-Token")
		w.Write([]byte(`{"id": 424242, "username": "plexuser", "thumb": "https://x/y.jpg"}`))
	}))
	defer srv.Close()
	svc := NewHTTPService("c")
	svc.BaseURL = srv.URL
	u, err := svc.User(context.Background(), "sekret")
	if err != nil {
		t.Fatal(err)
	}
	if gotToken != "sekret" || u.ID != 424242 || u.Username != "plexuser" {
		t.Errorf("user = %+v token=%q", u, gotToken)
	}
}

func TestAuthURL(t *testing.T) {
	got := AuthURL("cid", "https://game.example", Pin{ID: 7, Code: "XY"})
	for _, want := range []string{
		"https://app.plex.tv/auth#?",
		"clientID=cid",
		"code=XY",
		"forwardUrl=https", // url-encoded
		"pin%3D7",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("auth URL missing %q: %s", want, got)
		}
	}
}
