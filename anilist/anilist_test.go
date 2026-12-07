package anilist

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type request struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
	auth      string
}

// serve starts a fake AniList that answers each request with the next reply.
func serve(t *testing.T, replies ...func(w http.ResponseWriter)) (*Client, *[]request, *[]time.Duration) {
	t.Helper()
	var requests []request
	var sleeps []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		req.auth = r.Header.Get("Authorization")
		requests = append(requests, req)
		if len(requests) > len(replies) {
			t.Errorf("unexpected request %d", len(requests))
			return
		}
		replies[len(requests)-1](w)
	}))
	t.Cleanup(srv.Close)
	c := NewClient()
	c.URL = srv.URL
	c.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	return c, &requests, &sleeps
}

func body(s string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { _, _ = w.Write([]byte(s)) }
}

func limited(retryAfter string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}
}

const mediaReply = `{"data":{"Media":{"id":1482,"episodes":103,"status":"FINISHED","format":"TV",
"startDate":{"year":2006},"endDate":{"year":2008},
"title":{"romaji":"D.Gray-man","english":null,"native":"ディー・グレイマン"},"synonyms":["D. Gray-man"],
"mediaListEntry":{"progress":12,"status":"CURRENT","score":84.6}}}}`

func TestMedia(t *testing.T) {
	c, requests, _ := serve(t, body(mediaReply))
	m, err := c.Media(context.Background(), "tok", 1482)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != 1482 || m.Episodes != 103 || m.Status != MediaFinished || m.Year != 2006 || m.EndYear != 2008 {
		t.Errorf("unexpected media %+v", m)
	}
	if len(m.Titles) != 3 {
		t.Errorf("titles = %v, want the three non-empty names", m.Titles)
	}
	if m.Entry == nil || m.Entry.Progress != 12 || m.Entry.Status != StatusCurrent || m.Entry.Score != 85 {
		t.Errorf("unexpected entry %+v", m.Entry)
	}
	if got := (*requests)[0]; got.auth != "Bearer tok" || got.Variables["id"] != float64(1482) {
		t.Errorf("unexpected request %+v", got)
	}
}

func TestMediaNotFound(t *testing.T) {
	c, _, _ := serve(t, body(`{"data":{"Media":null}}`))
	if _, err := c.Media(context.Background(), "tok", 5); err == nil {
		t.Error("a null media should be an error")
	}
}

func TestSearch(t *testing.T) {
	c, requests, _ := serve(t, body(`{"data":{"Page":{"media":[
{"id":1,"format":"TV","startDate":{"year":1998},"title":{"english":"Cowboy Bebop"}},
{"id":5,"format":"MOVIE","startDate":{"year":2001},"title":{"romaji":"Cowboy Bebop: Tengoku no Tobira"}}]}}}`))
	got, err := c.Search(context.Background(), "Cowboy Bebop")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != 1 || got[1].Format != "MOVIE" || got[0].Entry != nil {
		t.Errorf("unexpected results %+v", got)
	}
	if req := (*requests)[0]; req.auth != "" || req.Variables["search"] != "Cowboy Bebop" {
		t.Errorf("unexpected request %+v", req)
	}
}

func TestSave(t *testing.T) {
	c, requests, _ := serve(t,
		body(`{"data":{"SaveMediaListEntry":{"id":9}}}`),
		body(`{"data":{"SaveMediaListEntry":{"id":9}}}`),
	)
	ctx := context.Background()
	if err := c.Save(ctx, "tok", Update{MediaID: 1, Progress: 4, Status: StatusCurrent}); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(ctx, "tok", Update{MediaID: 1, Score: 80}); err != nil {
		t.Fatal(err)
	}
	first, second := (*requests)[0].Variables, (*requests)[1].Variables
	if first["progress"] != float64(4) || first["status"] != StatusCurrent || first["scoreRaw"] != nil {
		t.Errorf("unexpected progress variables %v", first)
	}
	if second["scoreRaw"] != float64(80) || second["progress"] != nil || second["status"] != nil {
		t.Errorf("a score update should send only the score, got %v", second)
	}
}

func TestRateLimitRetries(t *testing.T) {
	c, requests, sleeps := serve(t, limited("7"), limited(""), body(mediaReply))
	if _, err := c.Media(context.Background(), "tok", 1482); err != nil {
		t.Fatal(err)
	}
	if len(*requests) != 3 {
		t.Errorf("made %d requests, want 3", len(*requests))
	}
	if got := *sleeps; len(got) != 2 || got[0] != 7*time.Second || got[1] != defaultPause {
		t.Errorf("slept %v, want Retry-After then the default", got)
	}
}

func TestRateLimitGivesUp(t *testing.T) {
	c, requests, _ := serve(t, limited("1"), limited("1"), limited("1"))
	_, err := c.Media(context.Background(), "tok", 1482)
	if err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("err = %v, want the rate limit error", err)
	}
	if len(*requests) != maxAttempts {
		t.Errorf("made %d requests, want %d", len(*requests), maxAttempts)
	}
}

func TestRateLimitStopsWhenCancelled(t *testing.T) {
	c, _, _ := serve(t, limited("1"))
	c.Sleep = sleep
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Media(ctx, "tok", 1482)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name  string
		reply func(http.ResponseWriter)
		want  string
	}{
		{"graphql error", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Unauthorized.","status":401}],"data":null}`))
		}, "Unauthorized."},
		{"not json", body("<html>"), "decode response"},
		{"bad status", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{}`))
		}, "unexpected status"},
		{"wrong shape", body(`{"data":[]}`), "decode data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, _ := serve(t, tt.reply)
			_, err := c.Search(context.Background(), "x")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestUnreachable(t *testing.T) {
	c := NewClient()
	c.URL = "http://127.0.0.1:1"
	if err := c.Save(context.Background(), "tok", Update{MediaID: 1}); err == nil {
		t.Error("an unreachable server should be an error")
	}
	c.URL = "://bad"
	if _, err := c.Search(context.Background(), "x"); err == nil {
		t.Error("a bad URL should be an error")
	}
}

func TestSleep(t *testing.T) {
	if err := sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleep = %v", err)
	}
}
