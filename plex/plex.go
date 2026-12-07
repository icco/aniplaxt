// Package plex parses Plex webhook payloads and reads a show's seasons from a Plex
// Media Server.
package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.icco.me/aniplaxt/mapping"
)

// Webhook event names this service acts on.
const (
	EventScrobble = "media.scrobble"
	EventRate     = "media.rate"
)

// maxPayload bounds a webhook body. Rate events carry a poster JPEG.
const maxPayload = 16 << 20

// ErrNoPayload means a webhook request had no payload form field.
var ErrNoPayload = errors.New("webhook has no payload field")

// Event is the part of a Plex webhook payload this service reads.
type Event struct {
	Event    string   `json:"event"`
	Account  Account  `json:"Account"`
	Metadata Metadata `json:"Metadata"`
}

// Account is the Plex user who triggered an Event.
type Account struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

// Metadata describes the media an Event is about.
type Metadata struct {
	Type                  string  `json:"type"`
	GUID                  string  `json:"guid"`
	ParentGUID            string  `json:"parentGuid"`
	GrandparentGUID       string  `json:"grandparentGuid"`
	Title                 string  `json:"title"`
	ParentTitle           string  `json:"parentTitle"`
	GrandparentTitle      string  `json:"grandparentTitle"`
	RatingKey             string  `json:"ratingKey"`
	ParentRatingKey       string  `json:"parentRatingKey"`
	GrandparentRatingKey  string  `json:"grandparentRatingKey"`
	Index                 int     `json:"index"`
	ParentIndex           int     `json:"parentIndex"`
	Year                  int     `json:"year"`
	OriginallyAvailableAt string  `json:"originallyAvailableAt"`
	UserRating            float64 `json:"userRating"`
}

// AirYear returns the year the item first aired, or zero when unknown.
func (m Metadata) AirYear() int {
	if len(m.OriginallyAvailableAt) >= 4 {
		var y int
		if _, err := fmt.Sscanf(m.OriginallyAvailableAt[:4], "%d", &y); err == nil {
			return y
		}
	}
	return m.Year
}

// ParseWebhook reads the JSON payload from a Plex webhook request.
func ParseWebhook(w http.ResponseWriter, r *http.Request) (*Event, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPayload)
	payload := r.FormValue("payload")
	if payload == "" {
		return nil, ErrNoPayload
	}
	var e Event
	if err := json.Unmarshal([]byte(payload), &e); err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	return &e, nil
}

// Client reads library metadata from a Plex Media Server.
type Client struct {
	// BaseURL is the server address, such as http://192.168.1.2:32400.
	BaseURL string
	// Token is a Plex authentication token.
	Token string
	// HTTP is the client used for requests.
	HTTP *http.Client
}

type leaves struct {
	MediaContainer struct {
		Metadata []struct {
			Index       int `json:"index"`
			ParentIndex int `json:"parentIndex"`
		} `json:"Metadata"`
	} `json:"MediaContainer"`
}

// Seasons returns the size and first episode number of each season of the
// show with the given rating key, keyed by season number.
func (c *Client) Seasons(ctx context.Context, showRatingKey string) (map[int]mapping.SeasonInfo, error) {
	u := strings.TrimRight(c.BaseURL, "/") + "/library/metadata/" + url.PathEscape(showRatingKey) + "/allLeaves"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build plex request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", c.Token)
	// Without an explicit size Plex may return only the first page.
	req.Header.Set("X-Plex-Container-Start", "0")
	req.Header.Set("X-Plex-Container-Size", "10000")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex episodes: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plex episodes: unexpected status %s", resp.Status)
	}

	var body leaves
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode plex episodes: %w", err)
	}
	seasons := map[int]mapping.SeasonInfo{}
	for _, e := range body.MediaContainer.Metadata {
		s := seasons[e.ParentIndex]
		if s.Count == 0 || e.Index < s.First {
			s.First = e.Index
		}
		s.Count++
		seasons[e.ParentIndex] = s
	}
	return seasons, nil
}
