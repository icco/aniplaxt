// Package anilist is a small AniList GraphQL client for reading and updating a
// user's anime list.
package anilist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// URL is the AniList GraphQL endpoint.
const URL = "https://graphql.anilist.co"

// List entry and media statuses used by this service.
const (
	StatusCurrent   = "CURRENT"
	StatusCompleted = "COMPLETED"
	StatusRepeating = "REPEATING"
	MediaFinished   = "FINISHED"
)

const (
	maxAttempts  = 3
	defaultPause = time.Minute
)

// Client talks to the AniList GraphQL API.
type Client struct {
	// URL is the endpoint requests are sent to.
	URL string
	// HTTP is the client used for requests.
	HTTP *http.Client
	// Sleep waits between attempts after a rate limit response.
	Sleep func(ctx context.Context, d time.Duration) error
}

// NewClient returns a Client for the public AniList API.
func NewClient() *Client {
	return &Client{
		URL:   URL,
		HTTP:  &http.Client{Timeout: 30 * time.Second},
		Sleep: sleep,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Media is an anime and, when read with a user's token, that user's list
// entry for it.
type Media struct {
	ID       int
	Episodes int
	Status   string
	Format   string
	Year     int
	EndYear  int
	Titles   []string
	Entry    *Entry
}

// Entry is a user's list entry for a Media. Score is on a 0 to 100 scale.
type Entry struct {
	Progress int
	Status   string
	Score    int
}

// Update is a change to a list entry. Zero fields are left as they are.
type Update struct {
	MediaID  int
	Progress int
	Status   string
	Score    int
}

type mediaJSON struct {
	ID        int    `json:"id"`
	Episodes  int    `json:"episodes"`
	Status    string `json:"status"`
	Format    string `json:"format"`
	StartDate struct {
		Year int `json:"year"`
	} `json:"startDate"`
	EndDate struct {
		Year int `json:"year"`
	} `json:"endDate"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Synonyms       []string `json:"synonyms"`
	MediaListEntry *struct {
		Progress int     `json:"progress"`
		Status   string  `json:"status"`
		Score    float64 `json:"score"`
	} `json:"mediaListEntry"`
}

func (m mediaJSON) media() Media {
	out := Media{ID: m.ID, Episodes: m.Episodes, Status: m.Status, Format: m.Format, Year: m.StartDate.Year, EndYear: m.EndDate.Year}
	for _, t := range append([]string{m.Title.English, m.Title.Romaji, m.Title.Native}, m.Synonyms...) {
		if t != "" {
			out.Titles = append(out.Titles, t)
		}
	}
	if e := m.MediaListEntry; e != nil {
		out.Entry = &Entry{Progress: e.Progress, Status: e.Status, Score: int(e.Score + 0.5)}
	}
	return out
}

const mediaFields = `id episodes status format startDate { year } endDate { year } title { romaji english native } synonyms`

const mediaQuery = `query ($id: Int) {
  Media(id: $id, type: ANIME) { ` + mediaFields + ` mediaListEntry { progress status score(format: POINT_100) } }
}`

const searchQuery = `query ($search: String) {
  Page(page: 1, perPage: 20) { media(search: $search, type: ANIME) { ` + mediaFields + ` } }
}`

const saveMutation = `mutation ($mediaId: Int, $progress: Int, $status: MediaListStatus, $scoreRaw: Int) {
  SaveMediaListEntry(mediaId: $mediaId, progress: $progress, status: $status, scoreRaw: $scoreRaw) { id }
}`

// Media returns an anime by ID along with the token owner's list entry.
func (c *Client) Media(ctx context.Context, token string, id int) (*Media, error) {
	var out struct {
		Media *mediaJSON `json:"Media"`
	}
	if err := c.do(ctx, token, mediaQuery, map[string]any{"id": id}, &out); err != nil {
		return nil, fmt.Errorf("anilist media %d: %w", id, err)
	}
	if out.Media == nil {
		return nil, fmt.Errorf("anilist media %d: not found", id)
	}
	m := out.Media.media()
	return &m, nil
}

// Search returns anime matching title, best match first.
func (c *Client) Search(ctx context.Context, title string) ([]Media, error) {
	var out struct {
		Page struct {
			Media []mediaJSON `json:"media"`
		} `json:"Page"`
	}
	if err := c.do(ctx, "", searchQuery, map[string]any{"search": title}, &out); err != nil {
		return nil, fmt.Errorf("anilist search %q: %w", title, err)
	}
	media := make([]Media, 0, len(out.Page.Media))
	for _, m := range out.Page.Media {
		media = append(media, m.media())
	}
	return media, nil
}

// Save applies u to the token owner's list, creating the entry if needed.
func (c *Client) Save(ctx context.Context, token string, u Update) error {
	vars := map[string]any{"mediaId": u.MediaID}
	if u.Progress > 0 {
		vars["progress"] = u.Progress
	}
	if u.Status != "" {
		vars["status"] = u.Status
	}
	if u.Score > 0 {
		vars["scoreRaw"] = u.Score
	}
	if err := c.do(ctx, token, saveMutation, vars, nil); err != nil {
		return fmt.Errorf("anilist save %d: %w", u.MediaID, err)
	}
	return nil
}

type gqlError struct {
	Message string `json:"message"`
	Status  int    `json:"status"`
}

// do posts a GraphQL request, waiting out rate limit responses.
func (c *Client) do(ctx context.Context, token, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}

	var last error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		wait, err := c.once(ctx, token, body, out)
		if err == nil {
			return nil
		}
		last = err
		if wait == 0 || attempt == maxAttempts {
			break
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return errors.Join(last, err)
		}
	}
	return last
}

// once makes a single request. A non-zero duration means the request was rate
// limited and may be retried after waiting that long.
func (c *Client) once(ctx context.Context, token string, body []byte, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		wait := defaultPause
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			wait = time.Duration(s) * time.Second
		}
		return wait, errors.New("rate limited")
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return 0, fmt.Errorf("decode response (%s): %w", resp.Status, err)
	}
	if len(envelope.Errors) > 0 {
		return 0, fmt.Errorf("%s (%s)", envelope.Errors[0].Message, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("unexpected status %s", resp.Status)
	}
	if out == nil {
		return 0, nil
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return 0, fmt.Errorf("decode data: %w", err)
	}
	return 0, nil
}
