package plex

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

const payload = `{
  "event": "media.scrobble",
  "Account": {"id": 1, "title": "alice"},
  "Metadata": {
    "type": "episode",
    "guid": "plex://episode/5e7362fb4a62f90040e89999",
    "parentGuid": "plex://season/5e7362fb4a62f90040e89888",
    "grandparentGuid": "plex://show/5e7362fb4a62f90040e89827",
    "grandparentTitle": "86 EIGHTY-SIX",
    "grandparentRatingKey": "42",
    "index": 14,
    "parentIndex": 1,
    "year": 2021,
    "originallyAvailableAt": "2022-01-08"
  }
}`

func webhook(t *testing.T, field, value string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField(field, value); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/webhook/s", &buf)
	r.Header.Set("Content-Type", w.FormDataContentType())
	return r
}

func TestParseWebhook(t *testing.T) {
	e, err := ParseWebhook(httptest.NewRecorder(), webhook(t, "payload", payload))
	if err != nil {
		t.Fatal(err)
	}
	md := e.Metadata
	if e.Event != EventScrobble || e.Account.Title != "alice" || md.GrandparentGUID != "plex://show/5e7362fb4a62f90040e89827" || md.Index != 14 || md.ParentIndex != 1 || md.GrandparentRatingKey != "42" {
		t.Errorf("unexpected event %+v", e)
	}
	if got := md.AirYear(); got != 2022 {
		t.Errorf("AirYear = %d, want 2022", got)
	}
}

func TestParseWebhookErrors(t *testing.T) {
	if _, err := ParseWebhook(httptest.NewRecorder(), webhook(t, "other", "x")); !errors.Is(err, ErrNoPayload) {
		t.Errorf("err = %v, want ErrNoPayload", err)
	}
	if _, err := ParseWebhook(httptest.NewRecorder(), webhook(t, "payload", "{")); err == nil {
		t.Error("bad JSON should be an error")
	}
}

func TestAirYearFallsBackToYear(t *testing.T) {
	if got := (Metadata{Year: 2016}).AirYear(); got != 2016 {
		t.Errorf("AirYear = %d, want 2016", got)
	}
	if got := (Metadata{Year: 2016, OriginallyAvailableAt: "soon"}).AirYear(); got != 2016 {
		t.Errorf("AirYear = %d, want 2016", got)
	}
}

func TestSeasonCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/library/metadata/42/children" || r.Header.Get("X-Plex-Token") != "tok" || r.Header.Get("X-Plex-Container-Size") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"index":1,"leafCount":39},{"index":2,"leafCount":35}]}}`))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/", Token: "tok", HTTP: srv.Client()}
	got, err := c.SeasonCounts(context.Background(), "42")
	if err != nil {
		t.Fatal(err)
	}
	if got[1] != 39 || got[2] != 35 {
		t.Errorf("counts = %v", got)
	}

	c.Token = "wrong"
	if _, err := c.SeasonCounts(context.Background(), "42"); err == nil {
		t.Error("a rejected token should be an error")
	}
}

func TestSeasonCountsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<xml/>"))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.SeasonCounts(context.Background(), "1"); err == nil {
		t.Error("a non-JSON body should be an error")
	}
	c.BaseURL = "http://127.0.0.1:1"
	if _, err := c.SeasonCounts(context.Background(), "1"); err == nil {
		t.Error("an unreachable server should be an error")
	}
	c.BaseURL = "://bad"
	if _, err := c.SeasonCounts(context.Background(), "1"); err == nil {
		t.Error("a bad URL should be an error")
	}
}
