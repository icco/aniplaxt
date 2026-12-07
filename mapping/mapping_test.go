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
	tests := []struct {
		name            string
		guid, title     string
		season, episode int
		counts          map[int]int
		want            Target
		ok              bool
	}{
		{"first cour", "plex://show/5e7362fb4a62f90040e89827", "", 1, 11, nil, Target{116589, 11}, true},
		{"second cour", "plex://show/5e7362fb4a62f90040e89827", "", 1, 14, nil, Target{131586, 3}, true},
		{"unmapped season", "plex://show/5e7362fb4a62f90040e89827", "", 2, 1, nil, Target{}, false},
		{"continuation numbered from one", "plex://show/aaaaaaaaaaaaaaaaaaaaaaaa", "", 2, 5, nil, Target{1482, 56}, true},
		{"continuation numbered absolutely", "plex://show/aaaaaaaaaaaaaaaaaaaaaaaa", "", 2, 60, nil, Target{1482, 60}, true},
		{"shared entry adds earlier seasons", "", "dragon ball z", 3, 2, map[int]int{1: 39, 2: 35}, Target{813, 76}, true},
		{"shared entry numbered absolutely", "", "Dragon Ball Z", 2, 45, map[int]int{1: 39}, Target{813, 45}, true},
		{"shared entry without counts", "", "Dragon Ball Z", 2, 3, nil, Target{}, false},
		{"movie spanning episodes", "plex://movie/5d77686c103a2d001f571373", "", 1, 1, nil, Target{1689, 3}, true},
		{"start at zero", "", "fate ubw", 1, 1, nil, Target{19603, 2}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seasons, found := table.Seasons(tt.guid, tt.title)
			if !found {
				t.Fatal("entry not found")
			}
			got, ok := Resolve(seasons, tt.season, tt.episode, tt.counts)
			if ok != tt.ok || got != tt.want {
				t.Errorf("Resolve = %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestNeedsCounts(t *testing.T) {
	table := load(t)
	dbz, _ := table.Seasons("", "Dragon Ball Z")
	if !NeedsCounts(dbz, 2, 1) {
		t.Error("season sharing an entry without a start should need counts")
	}
	if NeedsCounts(dbz, 1, 1) {
		t.Error("first season should not need counts")
	}
	gray, _ := table.Seasons("", "D.Gray-man")
	if NeedsCounts(gray, 2, 1) {
		t.Error("season with a start should not need counts")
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
