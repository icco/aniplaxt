// Package mapping reads PlexAniSync custom mapping files and resolves a Plex
// episode to an AniList entry and episode number.
package mapping

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Season maps one Plex season, or the part of it from Start on, to an AniList
// entry.
type Season struct {
	Season    int  `yaml:"season"`
	AnilistID int  `yaml:"anilist-id"`
	Start     *int `yaml:"start"`
}

// Entry is one show or movie in a mapping file.
type Entry struct {
	Title    string   `yaml:"title"`
	Synonyms []string `yaml:"synonyms"`
	GUID     string   `yaml:"guid"`
	Seasons  []Season `yaml:"seasons"`
}

type file struct {
	Entries []Entry `yaml:"entries"`
}

// Table looks up mapping entries by Plex GUID or title.
type Table struct {
	byGUID  map[string][]Season
	byTitle map[string][]Season
}

// Target is the AniList entry and episode number a Plex episode resolves to.
type Target struct {
	AnilistID int
	Progress  int
}

// Load reads the mapping file at path.
func Load(path string) (*Table, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the path is operator configuration
	if err != nil {
		return nil, fmt.Errorf("read mappings: %w", err)
	}
	return Parse(data)
}

// Parse builds a Table from mapping YAML. Later entries replace earlier ones
// with the same GUID or title, as PlexAniSync does.
func Parse(data []byte) (*Table, error) {
	var f file
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse mappings: %w", err)
	}

	t := &Table{byGUID: map[string][]Season{}, byTitle: map[string][]Season{}}
	guidForTitle := map[string]string{}
	for _, e := range f.Entries {
		if e.Title == "" || len(e.Seasons) == 0 {
			return nil, fmt.Errorf("parse mappings: entry %q needs a title and seasons", e.Title)
		}
		if e.GUID != "" {
			t.byGUID[e.GUID] = e.Seasons
		}
		for _, title := range append([]string{e.Title}, e.Synonyms...) {
			key := strings.ToLower(title)
			if old, ok := guidForTitle[key]; ok && e.GUID == "" {
				delete(t.byGUID, old)
			}
			t.byTitle[key] = e.Seasons
			if e.GUID != "" {
				guidForTitle[key] = e.GUID
			}
		}
	}
	return t, nil
}

// Len returns the number of distinct GUIDs and titles in the table.
func (t *Table) Len() int {
	return len(t.byGUID) + len(t.byTitle)
}

// Seasons returns the mapped seasons for a show or movie, by GUID first and
// then by title.
func (t *Table) Seasons(guid, title string) ([]Season, bool) {
	if s, ok := t.byGUID[guid]; ok && guid != "" {
		return s, true
	}
	s, ok := t.byTitle[strings.ToLower(title)]
	return s, ok
}

// IDs returns the distinct AniList IDs in seasons, limited to one season when
// season is above zero.
func IDs(seasons []Season, season int) []int {
	var ids []int
	seen := map[int]bool{}
	for _, s := range seasons {
		if (season > 0 && s.Season != season) || seen[s.AnilistID] {
			continue
		}
		seen[s.AnilistID] = true
		ids = append(ids, s.AnilistID)
	}
	return ids
}

// NeedsCounts reports whether resolving season needs the episode counts of
// earlier seasons: its AniList entry also covers earlier seasons and the
// mapping gives no start to place it.
func NeedsCounts(seasons []Season, season, episode int) bool {
	m, ok := pick(seasons, season, episode)
	return ok && m.Start == nil && len(earlier(seasons, m)) > 0
}

// Resolve maps episode of season to an AniList entry. counts holds the number
// of episodes in each Plex season and is only read when NeedsCounts is true.
// It reports false when the mapping does not cover the episode.
func Resolve(seasons []Season, season, episode int, counts map[int]int) (Target, bool) {
	m, ok := pick(seasons, season, episode)
	if !ok {
		return Target{}, false
	}
	before := earlier(seasons, m)

	switch {
	case len(before) == 0:
		return Target{m.AnilistID, episode - start(m) + 1}, true
	case m.Start != nil:
		// A start on a continuation season is the entry's episode number of
		// the season's first episode. Plex may number the season from 1 or
		// carry on from the previous season.
		if episode >= *m.Start {
			return Target{m.AnilistID, episode}, true
		}
		return Target{m.AnilistID, episode + *m.Start - 1}, true
	default:
		offset := 0
		for _, s := range before {
			n, known := counts[s]
			if !known {
				return Target{}, false
			}
			offset += n
		}
		if episode > offset {
			return Target{m.AnilistID, episode}, true
		}
		return Target{m.AnilistID, offset + episode}, true
	}
}

func start(s Season) int {
	if s.Start == nil {
		return 1
	}
	return *s.Start
}

// first returns the episode of its season that s begins at. A season that
// continues an earlier season's entry covers the season from its first
// episode, since its start is an offset into the entry instead.
func first(seasons []Season, s Season) int {
	if len(earlier(seasons, s)) > 0 {
		return 1
	}
	return start(s)
}

// pick returns the mapping of season that begins latest at or before episode.
func pick(seasons []Season, season, episode int) (Season, bool) {
	var best Season
	found := false
	for _, s := range seasons {
		if s.Season != season || first(seasons, s) > episode {
			continue
		}
		if !found || first(seasons, s) > first(seasons, best) {
			best, found = s, true
		}
	}
	return best, found
}

// earlier returns the seasons before m that map to the same AniList entry.
func earlier(seasons []Season, m Season) []int {
	var out []int
	seen := map[int]bool{}
	for _, s := range seasons {
		if s.AnilistID == m.AnilistID && s.Season < m.Season && !seen[s.Season] {
			seen[s.Season] = true
			out = append(out, s.Season)
		}
	}
	sort.Ints(out)
	return out
}
