// Package plex parses Plex webhook payloads and reads season sizes from a Plex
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

type children struct {
	MediaContainer struct {
		Metadata []struct {
			Index     int `json:"index"`
			LeafCount int `json:"leafCount"`
		} `json:"Metadata"`
	} `json:"MediaContainer"`
}

// SeasonCounts returns the number of episodes in each season of the show with
// the given rating key, keyed by season number.
func (c *Client) SeasonCounts(ctx context.Context, showRatingKey string) (map[int]int, error) {
	u := strings.TrimRight(c.BaseURL, "/") + "/library/metadata/" + url.PathEscape(showRatingKey) + "/children"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build plex request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", c.Token)
	// Without an explicit size Plex may return only the first page of seasons.
	req.Header.Set("X-Plex-Container-Start", "0")
	req.Header.Set("X-Plex-Container-Size", "1000")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("plex seasons: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plex seasons: unexpected status %s", resp.Status)
	}

	var body children
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode plex seasons: %w", err)
	}
	counts := map[int]int{}
	for _, s := range body.MediaContainer.Metadata {
		counts[s.Index] = s.LeafCount
	}
	return counts, nil
}
