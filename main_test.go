package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.icco.me/aniplaxt/plex"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(env(map[string]string{ //nolint:gosec // fixture values, not credentials
		"WEBHOOK_SECRET": "s3cret",
		"ANILIST_TOKENS": "Alice=aaa, bob=bbb,",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.port != "8080" || c.mappings != "/config/custom_mappings.yaml" || c.cache != "/data/search-cache.json" {
		t.Errorf("unexpected defaults %+v", c)
	}
	if c.tokens["alice"] != "aaa" || c.tokens["bob"] != "bbb" || len(c.tokens) != 2 {
		t.Errorf("tokens = %v", c.tokens)
	}

	bad := []map[string]string{
		{"ANILIST_TOKENS": "alice=aaa"},
		{"WEBHOOK_SECRET": "s"},
		{"WEBHOOK_SECRET": "s", "ANILIST_TOKENS": "alice"},
		{"WEBHOOK_SECRET": "s", "ANILIST_TOKENS": "=aaa"},
		{"WEBHOOK_SECRET": "s", "ANILIST_TOKENS": "alice=aaa", "PLEX_URL": "http://plex"},
	}
	for _, m := range bad {
		if _, err := loadConfig(env(m)); err == nil {
			t.Errorf("loadConfig(%v) should fail", m)
		}
	}
}

func jwt(payload string) string {
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".s"
}

func TestTokenExpiry(t *testing.T) {
	got, err := tokenExpiry(jwt(`{"exp":1818342422}`))
	if err != nil || got.Unix() != 1818342422 {
		t.Errorf("tokenExpiry = %v, %v", got, err)
	}
	for _, bad := range []string{"opaque", "a.!!!.c", jwt("nope"), jwt(`{}`)} {
		if _, err := tokenExpiry(bad); err == nil {
			t.Errorf("tokenExpiry(%q) should fail", bad)
		}
	}
}

func TestWarnExpiry(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	now := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) string { return jwt(fmt.Sprintf(`{"exp":%d}`, now.Add(d).Unix())) }
	warnExpiry(zap.New(core).Sugar(), map[string]string{
		"expired": at(-time.Hour),
		"soon":    at(24 * time.Hour),
		"fine":    at(300 * 24 * time.Hour),
		"opaque":  "not-a-jwt",
	}, now)

	got := map[string]string{}
	for _, e := range logs.All() {
		got[e.ContextMap()["account"].(string)] = e.Message
	}
	want := map[string]string{
		"expired": "anilist token has expired",
		"soon":    "anilist token expires soon",
		"opaque":  "could not read anilist token expiry",
	}
	if len(got) != len(want) {
		t.Fatalf("logs = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("log for %s = %q, want %q", k, got[k], v)
		}
	}
}

func mappingYAML(id int) []byte {
	return fmt.Appendf(nil, "entries:\n  - title: Ada's Show\n    seasons:\n      - season: 1\n        anilist-id: %d\n", id)
}

func TestReloader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mappings.yaml")
	r := &reloader{path: path, log: zap.NewNop().Sugar()}
	if _, err := r.get(); err == nil {
		t.Fatal("a missing file should be an error")
	}

	if err := os.WriteFile(path, []byte("entries: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.get(); err == nil {
		t.Fatal("a bad first load should be an error")
	}

	id := func() int {
		t.Helper()
		table, err := r.get()
		if err != nil {
			t.Fatal(err)
		}
		seasons, ok := table.Seasons("", "Ada's Show")
		if !ok {
			t.Fatal("entry not found")
		}
		return seasons[0].AnilistID
	}

	if err := os.WriteFile(path, mappingYAML(1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := id(); got != 1 {
		t.Errorf("id = %d, want 1", got)
	}
	first := r.table
	if id(); r.table != first {
		t.Error("an unchanged file should not be parsed again")
	}

	if err := os.WriteFile(path, mappingYAML(22), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := id(); got != 22 {
		t.Errorf("id after change = %d, want 22", got)
	}

	if err := os.WriteFile(path, []byte("entries: [ broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := id(); got != 22 {
		t.Errorf("id after a bad reload = %d, want the previous 22", got)
	}
}

func post(t *testing.T, h http.Handler, path, field, value string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField(field, value); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRouter(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	queue := make(chan *plex.Event, 1)
	h := router(zap.New(core).Sugar(), "s3cret", queue)
	scrobble := `{"event":"media.scrobble","Account":{"title":"alice"},"Metadata":{"type":"episode"}}`

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("healthz = %d", rec.Code)
	}

	tests := []struct {
		name               string
		path, field, value string
		want               int
	}{
		{"wrong secret", "/webhook/nope", "payload", scrobble, http.StatusNotFound},
		{"no secret", "/webhook", "payload", scrobble, http.StatusNotFound},
		{"no payload", "/webhook/s3cret", "other", "x", http.StatusBadRequest},
		{"other event", "/webhook/s3cret", "payload", `{"event":"media.play"}`, http.StatusOK},
		{"queued", "/webhook/s3cret", "payload", scrobble, http.StatusAccepted},
		{"queue full", "/webhook/s3cret", "payload", scrobble, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := post(t, h, tt.path, tt.field, tt.value).Code; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
		})
	}
	if e := <-queue; e.Account.Title != "alice" {
		t.Errorf("queued event = %+v", e)
	}
	for _, e := range logs.All() {
		for k, v := range e.ContextMap() {
			if s, ok := v.(string); ok && strings.Contains(s, "s3cret") {
				t.Errorf("log field %s leaks the secret: %q", k, s)
			}
		}
	}
}

type recorder struct {
	seen []string
}

func (r *recorder) Handle(_ context.Context, e *plex.Event) error {
	r.seen = append(r.seen, e.Event)
	if e.Event == "fail" {
		return errors.New("boom")
	}
	return nil
}

func TestWorkerDrainsQueueWhenStopping(t *testing.T) {
	core, logs := observer.New(zap.ErrorLevel)
	queue := make(chan *plex.Event, 2)
	stopping := make(chan struct{})
	rec := &recorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker(context.Background(), zap.New(core).Sugar(), rec, queue, stopping)
	}()

	queue <- &plex.Event{Event: "fail"}
	queue <- &plex.Event{Event: plex.EventScrobble}
	close(stopping)
	<-done

	if len(rec.seen) != 2 {
		t.Errorf("handled %v, want both events", rec.seen)
	}
	if logs.Len() != 1 {
		t.Errorf("logged %d errors, want 1", logs.Len())
	}
}
