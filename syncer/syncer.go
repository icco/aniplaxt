// Package syncer turns Plex webhook events into AniList list updates.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"go.icco.me/aniplaxt/anilist"
	"go.icco.me/aniplaxt/mapping"
	"go.icco.me/aniplaxt/plex"
	"go.uber.org/zap"
)

// AniList is the part of the AniList API the Syncer needs.
type AniList interface {
	Media(ctx context.Context, token string, id int) (*anilist.Media, error)
	Search(ctx context.Context, title string) ([]anilist.Media, error)
	Save(ctx context.Context, token string, u anilist.Update) error
}

// SeasonLister reports the size and numbering of each season of a Plex show.
type SeasonLister interface {
	Seasons(ctx context.Context, showRatingKey string) (map[int]mapping.SeasonInfo, error)
}

// Syncer applies Plex watch and rating events to AniList.
type Syncer struct {
	// Log receives one line per event outcome.
	Log *zap.SugaredLogger
	// AniList is the API client.
	AniList AniList
	// Mappings returns the current mapping table.
	Mappings func() (*mapping.Table, error)
	// Cache holds title search results.
	Cache *Cache
	// Tokens maps a lowercase Plex account name to an AniList token.
	Tokens map[string]string
	// Plex is optional and is only needed for shows whose seasons share one
	// AniList entry.
	Plex SeasonLister
}

// item is the show season or movie an event is about.
type item struct {
	guid, title, showKey string
	season, episode      int
	airYear              int
	movie                bool
}

func (i item) String() string {
	if i.movie {
		return i.title
	}
	return fmt.Sprintf("%s S%02dE%02d", i.title, i.season, i.episode)
}

// Handle processes one webhook event. Events for other accounts, other event
// types, and media that is not anime are ignored without error.
func (s *Syncer) Handle(ctx context.Context, e *plex.Event) error {
	token, ok := s.Tokens[strings.ToLower(e.Account.Title)]
	if !ok {
		s.Log.Debugw("ignoring event for unknown account", "account", e.Account.Title, "event", e.Event)
		return nil
	}
	switch e.Event {
	case plex.EventScrobble:
		return s.scrobble(ctx, token, e)
	case plex.EventRate:
		return s.rate(ctx, token, e)
	}
	return nil
}

func (s *Syncer) scrobble(ctx context.Context, token string, e *plex.Event) error {
	md := e.Metadata
	var it item
	switch md.Type {
	case "episode":
		it = item{guid: md.GrandparentGUID, title: md.GrandparentTitle, showKey: md.GrandparentRatingKey, season: md.ParentIndex, episode: md.Index, airYear: md.AirYear()}
	case "movie":
		it = item{guid: md.GUID, title: md.Title, season: 1, episode: 1, airYear: md.AirYear(), movie: true}
	default:
		return nil
	}
	if it.season < 1 || it.episode < 1 {
		s.Log.Infow("skipping special", "item", it.String(), "account", e.Account.Title)
		return nil
	}

	target, err := s.resolve(ctx, it)
	if err != nil {
		return fmt.Errorf("%s: %w", it, err)
	}
	if target.AnilistID == 0 {
		s.Log.Infow("no anilist match", "item", it.String(), "guid", it.guid, "account", e.Account.Title)
		return nil
	}

	media, err := s.AniList.Media(ctx, token, target.AnilistID)
	if err != nil {
		return fmt.Errorf("%s: %w", it, err)
	}
	update, reason := progress(media, target.Progress)
	log := s.Log.With("item", it.String(), "account", e.Account.Title, "anilist_id", media.ID)
	if update == nil {
		log.Infow("no update needed", "reason", reason, "progress", target.Progress)
		return nil
	}
	if err := s.AniList.Save(ctx, token, *update); err != nil {
		return fmt.Errorf("%s: %w", it, err)
	}
	log.Infow("updated anilist", "progress", update.Progress, "status", update.Status)
	return nil
}

// progress decides how watching up to episode watched changes a list entry.
// It never lowers progress and leaves completed entries alone.
func progress(m *anilist.Media, watched int) (*anilist.Update, string) {
	if m.Episodes > 0 && watched > m.Episodes {
		watched = m.Episodes
	}
	status := anilist.StatusCurrent
	if m.Entry != nil && m.Entry.Status == anilist.StatusRepeating {
		status = anilist.StatusRepeating
	}
	if m.Episodes > 0 && watched >= m.Episodes && m.Status == anilist.MediaFinished {
		status = anilist.StatusCompleted
	}
	if e := m.Entry; e != nil {
		switch {
		case e.Status == anilist.StatusCompleted:
			return nil, "already completed"
		case watched < e.Progress:
			return nil, "anilist is ahead"
		case watched == e.Progress && status != anilist.StatusCompleted:
			return nil, "anilist is up to date"
		}
	}
	return &anilist.Update{MediaID: m.ID, Progress: watched, Status: status}, ""
}

func (s *Syncer) rate(ctx context.Context, token string, e *plex.Event) error {
	md := e.Metadata
	score := int(math.Round(md.UserRating * 10))
	if score <= 0 {
		return nil
	}

	var it item
	switch md.Type {
	case "movie":
		it = item{guid: md.GUID, title: md.Title, season: 1, episode: 1, airYear: md.AirYear(), movie: true}
	case "season":
		if md.Index < 1 {
			return nil
		}
		it = item{guid: md.ParentGUID, title: md.ParentTitle, season: md.Index, episode: 1, airYear: md.AirYear()}
	case "show":
		it = item{guid: md.GUID, title: md.Title, episode: 1, airYear: md.AirYear()}
	default:
		return nil
	}

	ids, err := s.rated(ctx, it)
	if err != nil {
		return fmt.Errorf("rate %s: %w", it.title, err)
	}
	var errs []error
	for _, id := range ids {
		media, err := s.AniList.Media(ctx, token, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		log := s.Log.With("title", it.title, "account", e.Account.Title, "anilist_id", id)
		if media.Entry == nil || media.Entry.Score == score {
			log.Infow("no score update needed", "score", score, "on_list", media.Entry != nil)
			continue
		}
		if err := s.AniList.Save(ctx, token, anilist.Update{MediaID: id, Score: score}); err != nil {
			errs = append(errs, err)
			continue
		}
		log.Infow("updated anilist score", "score", score)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("rate %s: %w", it.title, err)
	}
	return nil
}

// rated returns the AniList entries a rating applies to: every mapped entry
// of the rated show or season, or the title search match when unmapped.
func (s *Syncer) rated(ctx context.Context, it item) ([]int, error) {
	table, err := s.Mappings()
	if err != nil {
		return nil, err
	}
	if seasons, ok := table.Seasons(it.guid, it.title); ok {
		if ids := mapping.IDs(seasons, it.season); len(ids) > 0 {
			return ids, nil
		}
	}
	if it.season == 0 {
		it.season = 1
	}
	id, err := s.search(ctx, it)
	if err != nil || id == 0 {
		return nil, err
	}
	return []int{id}, nil
}

// resolve finds the AniList entry and episode for it, from the mappings when
// they cover its season and from a title search otherwise. A zero target
// means it is not anime as far as AniList can tell.
func (s *Syncer) resolve(ctx context.Context, it item) (mapping.Target, error) {
	table, err := s.Mappings()
	if err != nil {
		return mapping.Target{}, err
	}
	if seasons, ok := table.Seasons(it.guid, it.title); ok && len(mapping.IDs(seasons, it.season)) > 0 {
		var info map[int]mapping.SeasonInfo
		if mapping.NeedsSeasons(seasons, it.season, it.episode) {
			if s.Plex == nil {
				return mapping.Target{}, errors.New("mapping puts several seasons on one entry, set PLEX_URL and PLEX_TOKEN to resolve it")
			}
			if info, err = s.Plex.Seasons(ctx, it.showKey); err != nil {
				return mapping.Target{}, err
			}
		}
		target, ok := mapping.Resolve(seasons, it.season, it.episode, info)
		if !ok {
			return mapping.Target{}, errors.New("mapping does not cover this episode")
		}
		return target, nil
	}

	id, err := s.search(ctx, it)
	if err != nil {
		return mapping.Target{}, err
	}
	return mapping.Target{AnilistID: id, Progress: it.episode}, nil
}

// search finds the AniList entry for an unmapped title, asking AniList at
// most once per title and season.
func (s *Syncer) search(ctx context.Context, it item) (int, error) {
	key := fmt.Sprintf("%s|%d", it.guid, it.season)
	if it.guid == "" {
		key = fmt.Sprintf("title:%s|%d", strings.ToLower(it.title), it.season)
	}
	if id, ok := s.Cache.Get(key); ok {
		return id, nil
	}

	title := searchTitle(it.title)
	results, err := s.AniList.Search(ctx, title)
	if err != nil {
		return 0, err
	}
	id := bestMatch(results, title, it.season, it.airYear, it.movie)
	if err := s.Cache.Put(key, id); err != nil {
		s.Log.Errorw("could not save search cache", zap.Error(err))
	}
	return id, nil
}
