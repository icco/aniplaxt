package mapping

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const fixture = `
entries:
  - title: 86 EIGHTY-SIX
    guid: plex://show/5e7362fb4a62f90040e89827
    seasons:
      - season: 1
        anilist-id: 116589
      - season: 1
        anilist-id: 131586
        start: 12
  - title: D.Gray-man
    guid: plex://show/aaaaaaaaaaaaaaaaaaaaaaaa
    seasons:
      - season: 1
        anilist-id: 1482
      - season: 2
        anilist-id: 1482
        start: 52
  - title: Dragon Ball Z
    guid: plex://show/bbbbbbbbbbbbbbbbbbbbbbbb
    seasons:
      - season: 1
        anilist-id: 813
      - season: 2
        anilist-id: 813
      - season: 3
        anilist-id: 813
  - title: 5 Centimeters per Second
    guid: plex://movie/5d77686c103a2d001f571373
    seasons:
      - season: 1
        anilist-id: 1689
        start: -1
  - title: Fate/stay night [Unlimited Blade Works]
    synonyms:
      - Fate UBW
    seasons:
      - season: 1
        anilist-id: 19603
        start: 0
`

func load(t *testing.T) *Table {
	t.Helper()
	table, err := Parse([]byte(fixture))
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestResolve(t *testing.T) {
	table := load(t)
	const (
		eightySix = "plex://show/5e7362fb4a62f90040e89827"
		grayMan   = "plex://show/aaaaaaaaaaaaaaaaaaaaaaaa"
		dbz       = "plex://show/bbbbbbbbbbbbbbbbbbbbbbbb"
	)
	relative := map[int]SeasonInfo{1: {Count: 39, First: 1}, 2: {Count: 52, First: 1}, 3: {Count: 30, First: 1}}
	absolute := map[int]SeasonInfo{1: {Count: 39, First: 1}, 2: {Count: 52, First: 40}}
	tests := []struct {
		name            string
		guid, title     string
		season, episode int
		info            map[int]SeasonInfo
		want            Target
		ok              bool
	}{
		{"first cour", eightySix, "", 1, 11, nil, Target{116589, 11}, true},
		{"second cour", eightySix, "", 1, 14, nil, Target{131586, 3}, true},
		{"unmapped season", eightySix, "", 2, 1, nil, Target{}, false},
		{"continuation numbered from one", grayMan, "", 2, 5, relative, Target{1482, 56}, true},
		{"continuation numbered from one, past its start", grayMan, "", 2, 52, relative, Target{1482, 103}, true},
		{"continuation numbered absolutely", grayMan, "", 2, 60, absolute, Target{1482, 60}, true},
		{"continuation without season info", grayMan, "", 2, 5, nil, Target{}, false},
		{"shared entry adds earlier seasons", dbz, "", 3, 2, relative, Target{813, 93}, true},
		{"shared entry past the earlier total", dbz, "", 2, 45, relative, Target{813, 84}, true},
		{"shared entry numbered absolutely", dbz, "", 2, 45, absolute, Target{813, 45}, true},
		{"shared entry missing an earlier season", dbz, "", 3, 2, map[int]SeasonInfo{3: {Count: 30, First: 1}}, Target{}, false},
		{"movie spanning episodes", "plex://movie/5d77686c103a2d001f571373", "", 1, 1, nil, Target{1689, 3}, true},
		{"start at zero", "", "fate ubw", 1, 1, nil, Target{19603, 2}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seasons, found := table.Seasons(tt.guid, tt.title)
			if !found {
				t.Fatal("entry not found")
			}
			got, ok := Resolve(seasons, tt.season, tt.episode, tt.info)
			if ok != tt.ok || got != tt.want {
				t.Errorf("Resolve = %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestNeedsSeasons(t *testing.T) {
	table := load(t)
	dbz, _ := table.Seasons("plex://show/bbbbbbbbbbbbbbbbbbbbbbbb", "")
	if !NeedsSeasons(dbz, 2, 1) {
		t.Error("a season sharing an entry should need season info")
	}
	if NeedsSeasons(dbz, 1, 1) {
		t.Error("the first season should not need season info")
	}
	gray, _ := table.Seasons("plex://show/aaaaaaaaaaaaaaaaaaaaaaaa", "")
	if !NeedsSeasons(gray, 2, 1) {
		t.Error("a continuation with a start should need season info")
	}
}

func TestGUIDEntriesIgnoreTitle(t *testing.T) {
	table := load(t)
	if _, ok := table.Seasons("plex://show/ffffffffffffffffffffffff", "Dragon Ball Z"); ok {
		t.Error("an entry with a GUID should not match another show of the same title")
	}
}

func TestIDs(t *testing.T) {
	table := load(t)
	seasons, _ := table.Seasons("plex://show/5e7362fb4a62f90040e89827", "")
	if got, want := IDs(seasons, 0), []int{116589, 131586}; !reflect.DeepEqual(got, want) {
		t.Errorf("IDs(all) = %v, want %v", got, want)
	}
	if got := IDs(seasons, 2); len(got) != 0 {
		t.Errorf("IDs(season 2) = %v, want none", got)
	}
}

func TestSeasonsLookup(t *testing.T) {
	table := load(t)
	if _, ok := table.Seasons("plex://show/unknown", "Nothing"); ok {
		t.Error("unknown show should not be found")
	}
	if _, ok := table.Seasons("", ""); ok {
		t.Error("empty lookup should not be found")
	}
	if table.Len() == 0 {
		t.Error("Len should count entries")
	}
}

func TestLaterEntryWithoutGUIDReplacesEarlier(t *testing.T) {
	table, err := Parse([]byte(`
entries:
  - title: Bob's Show
    guid: plex://show/cccccccccccccccccccccccc
    seasons:
      - season: 1
        anilist-id: 1
  - title: Bob's Show
    seasons:
      - season: 1
        anilist-id: 2
`))
	if err != nil {
		t.Fatal(err)
	}
	seasons, ok := table.Seasons("plex://show/cccccccccccccccccccccccc", "Bob's Show")
	if !ok || seasons[0].AnilistID != 2 {
		t.Errorf("got %+v, want the later entry", seasons)
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{"entries: [", "entries:\n  - title: Alice\n"} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mappings.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path + ".missing"); err == nil {
		t.Error("Load of a missing file should fail")
	}
}
