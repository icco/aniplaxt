package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.icco.me/aniplaxt/anilist"
	"go.icco.me/aniplaxt/mapping"
	"go.icco.me/aniplaxt/plex"
	"go.uber.org/zap"
)

const mappings = `
entries:
  - title: 86 EIGHTY-SIX
    guid: plex://show/5e7362fb4a62f90040e89827
    seasons:
      - season: 1
        anilist-id: 116589
      - season: 1
        anilist-id: 131586
        start: 12
  - title: Dragon Ball Z
    guid: plex://show/bbbbbbbbbbbbbbbbbbbbbbbb
    seasons:
      - season: 1
        anilist-id: 813
      - season: 2
        anilist-id: 813
  - title: A Silent Voice
    guid: plex://movie/5d776c0ead5437001f7b25d6
    seasons:
      - season: 1
        anilist-id: 20954
`

type fakeAniList struct {
	media    map[int]*anilist.Media
	results  []anilist.Media
	searches []string
	saves    []anilist.Update
	tokens   []string
	err      error
	saveErr  error
}

func (f *fakeAniList) Media(_ context.Context, token string, id int) (*anilist.Media, error) {
	f.tokens = append(f.tokens, token)
	if f.err != nil {
		return nil, f.err
	}
	if m, ok := f.media[id]; ok {
		return m, nil
	}
	return &anilist.Media{ID: id, Episodes: 12, Status: anilist.MediaFinished}, nil
}

func (f *fakeAniList) Search(_ context.Context, title string) ([]anilist.Media, error) {
	f.searches = append(f.searches, title)
	return f.results, f.err
}

func (f *fakeAniList) Save(_ context.Context, _ string, u anilist.Update) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saves = append(f.saves, u)
	return nil
}

type fakePlex struct {
	seasons map[int]mapping.SeasonInfo
	err     error
}

func (f fakePlex) Seasons(context.Context, string) (map[int]mapping.SeasonInfo, error) {
	return f.seasons, f.err
}

func newSyncer(t *testing.T, al *fakeAniList) *Syncer {
	t.Helper()
	table, err := mapping.Parse([]byte(mappings))
	if err != nil {
		t.Fatal(err)
	}
	cache, err := OpenCache("")
	if err != nil {
		t.Fatal(err)
	}
	return &Syncer{
		Log:      zap.NewNop().Sugar(),
		AniList:  al,
		Mappings: func() (*mapping.Table, error) { return table, nil },
		Cache:    cache,
		Tokens:   map[string]string{"alice": "alice-token"},
	}
}

func episode(guid, title string, season, ep int) *plex.Event {
	return &plex.Event{
		Event:   plex.EventScrobble,
		Account: plex.Account{Title: "Alice"},
		Metadata: plex.Metadata{
			Type: "episode", GrandparentGUID: guid, GrandparentTitle: title, GrandparentRatingKey: "7",
			ParentIndex: season, Index: ep, OriginallyAvailableAt: "2021-06-01",
		},
	}
}

func handle(t *testing.T, s *Syncer, e *plex.Event) {
	t.Helper()
	if err := s.Handle(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func TestScrobbleMapped(t *testing.T) {
	al := &fakeAniList{media: map[int]*anilist.Media{
		131586: {ID: 131586, Episodes: 12, Status: anilist.MediaFinished, Entry: &anilist.Entry{Progress: 2, Status: anilist.StatusCurrent}},
	}}
	s := newSyncer(t, al)
	handle(t, s, episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 1, 14))

	want := []anilist.Update{{MediaID: 131586, Progress: 3, Status: anilist.StatusCurrent}}
	if !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}
	if len(al.searches) != 0 {
		t.Errorf("a mapped show should not be searched for, got %v", al.searches)
	}
	if al.tokens[0] != "alice-token" {
		t.Errorf("token = %q, want the account's token", al.tokens[0])
	}
}

func TestProgress(t *testing.T) {
	finished := func(e *anilist.Entry) *anilist.Media {
		return &anilist.Media{ID: 1, Episodes: 12, Status: anilist.MediaFinished, Entry: e}
	}
	tests := []struct {
		name    string
		media   *anilist.Media
		watched int
		want    *anilist.Update
	}{
		{"new entry", finished(nil), 1, &anilist.Update{MediaID: 1, Progress: 1, Status: anilist.StatusCurrent}},
		{"last episode completes", finished(&anilist.Entry{Progress: 11, Status: anilist.StatusCurrent}), 12, &anilist.Update{MediaID: 1, Progress: 12, Status: anilist.StatusCompleted}},
		{"past the end is clamped", finished(nil), 15, &anilist.Update{MediaID: 1, Progress: 12, Status: anilist.StatusCompleted}},
		{"never lowers progress", finished(&anilist.Entry{Progress: 8, Status: anilist.StatusCurrent}), 3, nil},
		{"same progress", finished(&anilist.Entry{Progress: 8, Status: anilist.StatusCurrent}), 8, nil},
		{"finished after the last episode was synced", finished(&anilist.Entry{Progress: 12, Status: anilist.StatusCurrent}), 12, &anilist.Update{MediaID: 1, Progress: 12, Status: anilist.StatusCompleted}},
		{"completed is left alone", finished(&anilist.Entry{Progress: 12, Status: anilist.StatusCompleted}), 5, nil},
		{"rewatch stays repeating", finished(&anilist.Entry{Progress: 2, Status: anilist.StatusRepeating}), 3, &anilist.Update{MediaID: 1, Progress: 3, Status: anilist.StatusRepeating}},
		{"paused becomes current", finished(&anilist.Entry{Progress: 2, Status: "PAUSED"}), 3, &anilist.Update{MediaID: 1, Progress: 3, Status: anilist.StatusCurrent}},
		{"airing show is not completed", &anilist.Media{ID: 1, Episodes: 12, Status: "RELEASING"}, 12, &anilist.Update{MediaID: 1, Progress: 12, Status: anilist.StatusCurrent}},
		{"unknown length", &anilist.Media{ID: 1, Status: "RELEASING"}, 40, &anilist.Update{MediaID: 1, Progress: 40, Status: anilist.StatusCurrent}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := progress(tt.media, tt.watched)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("progress = %+v, want %+v", got, tt.want)
			}
			if (got == nil) != (reason != "") {
				t.Errorf("reason = %q for update %+v", reason, got)
			}
		})
	}
}

func TestScrobbleNoUpdate(t *testing.T) {
	al := &fakeAniList{media: map[int]*anilist.Media{
		116589: {ID: 116589, Episodes: 11, Entry: &anilist.Entry{Progress: 11, Status: anilist.StatusCompleted}},
	}}
	s := newSyncer(t, al)
	handle(t, s, episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 1, 4))
	if len(al.saves) != 0 {
		t.Errorf("saves = %+v, want none", al.saves)
	}
}

func TestScrobbleMovie(t *testing.T) {
	al := &fakeAniList{media: map[int]*anilist.Media{20954: {ID: 20954, Episodes: 1, Status: anilist.MediaFinished}}}
	s := newSyncer(t, al)
	handle(t, s, &plex.Event{
		Event:    plex.EventScrobble,
		Account:  plex.Account{Title: "alice"},
		Metadata: plex.Metadata{Type: "movie", GUID: "plex://movie/5d776c0ead5437001f7b25d6", Title: "A Silent Voice", Year: 2016},
	})
	want := []anilist.Update{{MediaID: 20954, Progress: 1, Status: anilist.StatusCompleted}}
	if !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}
}

func TestIgnoredEvents(t *testing.T) {
	al := &fakeAniList{}
	s := newSyncer(t, al)

	other := episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 1, 1)
	other.Account.Title = "bob"
	handle(t, s, other)

	special := episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 0, 1)
	handle(t, s, special)

	track := episode("", "", 1, 1)
	track.Metadata.Type = "track"
	handle(t, s, track)

	play := episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 1, 1)
	play.Event = "media.play"
	handle(t, s, play)

	if len(al.tokens)+len(al.searches)+len(al.saves) != 0 {
		t.Errorf("ignored events reached anilist: %+v", al)
	}
}

func TestScrobbleSearchIsCached(t *testing.T) {
	al := &fakeAniList{results: []anilist.Media{
		{ID: 154587, Format: "TV", Year: 2023, EndYear: 2024, Titles: []string{"Frieren: Beyond Journey’s End", "Sousou no Frieren"}},
	}}
	s := newSyncer(t, al)
	first := episode("plex://show/aaaaaaaaaaaaaaaaaaaaaaaa", "Frieren: Beyond Journey's End (2023)", 1, 3)
	first.Metadata.OriginallyAvailableAt = "2023-10-06"
	handle(t, s, first)
	handle(t, s, first)

	if !reflect.DeepEqual(al.searches, []string{"Frieren: Beyond Journey's End"}) {
		t.Errorf("searches = %v, want one search without the year suffix", al.searches)
	}
	if len(al.saves) != 2 || al.saves[0].MediaID != 154587 || al.saves[0].Progress != 3 {
		t.Errorf("saves = %+v", al.saves)
	}
}

func TestScrobbleNotAnimeIsCached(t *testing.T) {
	al := &fakeAniList{results: []anilist.Media{{ID: 9, Format: "TV", Year: 2010, Titles: []string{"Something Else"}}}}
	s := newSyncer(t, al)
	e := &plex.Event{
		Event:    plex.EventScrobble,
		Account:  plex.Account{Title: "alice"},
		Metadata: plex.Metadata{Type: "movie", Title: "The Royal Tenenbaums", Year: 2001},
	}
	handle(t, s, e)
	handle(t, s, e)
	if len(al.searches) != 1 || len(al.tokens) != 0 || len(al.saves) != 0 {
		t.Errorf("want one search and no list calls, got %+v", al)
	}
}

func TestScrobbleSharedEntry(t *testing.T) {
	al := &fakeAniList{media: map[int]*anilist.Media{813: {ID: 813, Episodes: 291, Status: anilist.MediaFinished}}}
	s := newSyncer(t, al)
	e := episode("plex://show/bbbbbbbbbbbbbbbbbbbbbbbb", "Dragon Ball Z", 2, 3)

	if err := s.Handle(context.Background(), e); err == nil || !strings.Contains(err.Error(), "PLEX_URL") {
		t.Errorf("err = %v, want a hint to configure Plex", err)
	}

	s.Plex = fakePlex{err: errors.New("plex is down")}
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a Plex failure should be an error")
	}

	s.Plex = fakePlex{seasons: map[int]mapping.SeasonInfo{1: {Count: 39, First: 1}, 2: {Count: 35, First: 1}}}
	handle(t, s, e)
	want := []anilist.Update{{MediaID: 813, Progress: 42, Status: anilist.StatusCurrent}}
	if !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}

	s.Plex = fakePlex{seasons: map[int]mapping.SeasonInfo{}}
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("missing season info should be an error")
	}
}

func TestScrobbleErrors(t *testing.T) {
	e := episode("plex://show/5e7362fb4a62f90040e89827", "86 EIGHTY-SIX", 1, 4)

	al := &fakeAniList{err: errors.New("boom")}
	s := newSyncer(t, al)
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a media failure should be an error")
	}
	if err := s.Handle(context.Background(), episode("", "Unmapped", 1, 1)); err == nil {
		t.Error("a search failure should be an error")
	}

	al = &fakeAniList{saveErr: errors.New("boom")}
	s = newSyncer(t, al)
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a save failure should be an error")
	}

	s.Mappings = func() (*mapping.Table, error) { return nil, errors.New("no file") }
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a mapping failure should be an error")
	}
	rate := &plex.Event{Event: plex.EventRate, Account: plex.Account{Title: "alice"}, Metadata: plex.Metadata{Type: "show", Title: "x", UserRating: 8}}
	if err := s.Handle(context.Background(), rate); err == nil {
		t.Error("a mapping failure should fail a rating too")
	}
}

func rating(kind string, md plex.Metadata) *plex.Event {
	md.Type = kind
	return &plex.Event{Event: plex.EventRate, Account: plex.Account{Title: "alice"}, Metadata: md}
}

func TestRate(t *testing.T) {
	onList := func(id, score int) *anilist.Media {
		return &anilist.Media{ID: id, Entry: &anilist.Entry{Progress: 1, Status: anilist.StatusCurrent, Score: score}}
	}
	al := &fakeAniList{media: map[int]*anilist.Media{
		116589: onList(116589, 0),
		131586: onList(131586, 85),
		20954:  onList(20954, 70),
		813:    {ID: 813},
	}}
	s := newSyncer(t, al)

	handle(t, s, rating("show", plex.Metadata{GUID: "plex://show/5e7362fb4a62f90040e89827", Title: "86 EIGHTY-SIX", UserRating: 8.5}))
	handle(t, s, rating("movie", plex.Metadata{GUID: "plex://movie/5d776c0ead5437001f7b25d6", Title: "A Silent Voice", UserRating: 10}))
	handle(t, s, rating("season", plex.Metadata{ParentGUID: "plex://show/bbbbbbbbbbbbbbbbbbbbbbbb", ParentTitle: "Dragon Ball Z", Index: 2, UserRating: 6}))
	handle(t, s, rating("episode", plex.Metadata{GrandparentTitle: "86 EIGHTY-SIX", UserRating: 9}))
	handle(t, s, rating("show", plex.Metadata{GUID: "plex://show/5e7362fb4a62f90040e89827", UserRating: -1}))
	handle(t, s, rating("season", plex.Metadata{ParentGUID: "plex://show/5e7362fb4a62f90040e89827", ParentTitle: "86 EIGHTY-SIX", Index: 0, UserRating: 2}))

	want := []anilist.Update{{MediaID: 116589, Score: 85}, {MediaID: 20954, Score: 100}}
	if !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}
}

func TestRateUnmapped(t *testing.T) {
	al := &fakeAniList{
		results: []anilist.Media{{ID: 21, Format: "TV", Year: 1999, Titles: []string{"ONE PIECE"}}},
		media:   map[int]*anilist.Media{21: {ID: 21, Entry: &anilist.Entry{Progress: 5, Score: 50}}},
	}
	s := newSyncer(t, al)
	handle(t, s, rating("show", plex.Metadata{GUID: "plex://show/dddddddddddddddddddddddd", Title: "One Piece", UserRating: 9}))
	if want := []anilist.Update{{MediaID: 21, Score: 90}}; !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}

	al.results = nil
	handle(t, s, rating("show", plex.Metadata{Title: "Not Anime", UserRating: 9}))
	if len(al.saves) != 1 {
		t.Errorf("an unmatched rating should save nothing, got %+v", al.saves)
	}
}

func TestRateErrors(t *testing.T) {
	e := rating("show", plex.Metadata{GUID: "plex://show/5e7362fb4a62f90040e89827", UserRating: 8})

	s := newSyncer(t, &fakeAniList{err: errors.New("boom")})
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a media failure should be an error")
	}

	al := &fakeAniList{saveErr: errors.New("boom"), media: map[int]*anilist.Media{
		116589: {ID: 116589, Entry: &anilist.Entry{}}, 131586: {ID: 131586, Entry: &anilist.Entry{}},
	}}
	s = newSyncer(t, al)
	if err := s.Handle(context.Background(), e); err == nil {
		t.Error("a save failure should be an error")
	}
}

func TestBestMatch(t *testing.T) {
	results := []anilist.Media{
		{ID: 1, Format: "TV", Year: 2001, EndYear: 2001, Titles: []string{"Fruits Basket"}},
		{ID: 2, Format: "TV", Year: 2019, EndYear: 2019, Titles: []string{"Fruits Basket 1st Season", "Fruits Basket"}},
		{ID: 3, Format: "TV", Year: 2020, EndYear: 2020, Titles: []string{"Fruits Basket 2nd Season"}},
		{ID: 4, Format: "MOVIE", Year: 2022, EndYear: 2022, Titles: []string{"Fruits Basket"}},
	}
	tests := []struct {
		name            string
		title           string
		season, airYear int
		movie           bool
		want            int
	}{
		{"original", "Fruits Basket", 1, 2001, false, 1},
		{"remake", "Fruits Basket", 1, 2019, false, 2},
		{"second season by ordinal", "Fruits Basket", 2, 2020, false, 3},
		{"movie", "Fruits Basket", 1, 2022, true, 4},
		{"aired before any entry", "Fruits Basket", 1, 1995, false, 0},
		{"aired long after the entry ended", "Fruits Basket", 1, 2010, false, 0},
		{"unknown air year takes the latest", "Fruits Basket", 1, 0, false, 2},
		{"different name", "Fruits", 1, 2019, false, 0},
		{"no letters", "???", 1, 2019, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bestMatch(results, tt.title, tt.season, tt.airYear, tt.movie); got != tt.want {
				t.Errorf("bestMatch = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTitleHelpers(t *testing.T) {
	if got := roman(14); got != "XIV" {
		t.Errorf("roman(14) = %q", got)
	}
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st"} {
		if got := ordinal(n); got != want {
			t.Errorf("ordinal(%d) = %q, want %q", n, got, want)
		}
	}
	if got := clean("Re:ZERO -Starting Life- 葬送"); got != "rezerostartinglife葬送" {
		t.Errorf("clean = %q", got)
	}
	want := wanted("Bob", 2)
	for _, name := range []string{"bobii", "bobseason2", "bobpart2", "bob2", "bob2ndseason", "bob2ndthread"} {
		if !want[name] {
			t.Errorf("wanted is missing %q", name)
		}
	}
}

func TestCachePersistsAndExpiresMisses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	c, err := OpenCache(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	if err := c.Put("hit", 5); err != nil {
		t.Fatal(err)
	}
	if err := c.Put("miss", 0); err != nil {
		t.Fatal(err)
	}

	c, err = OpenCache(path)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now.Add(missTTL / 2) }
	if id, ok := c.Get("hit"); !ok || id != 5 {
		t.Errorf("hit = %d, %v", id, ok)
	}
	if id, ok := c.Get("miss"); !ok || id != 0 {
		t.Errorf("recent miss = %d, %v; want a cached miss", id, ok)
	}
	if _, ok := c.Get("absent"); ok {
		t.Error("absent key should not be cached")
	}

	c.now = func() time.Time { return now.Add(2 * missTTL) }
	if _, ok := c.Get("miss"); ok {
		t.Error("an old miss should be searched for again")
	}
	if _, ok := c.Get("hit"); !ok {
		t.Error("a hit should not expire")
	}
}

func TestCacheErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCache(bad); err == nil {
		t.Error("a corrupt cache should be an error")
	}
	if _, err := OpenCache(dir); err == nil {
		t.Error("a directory should be an error")
	}

	c, err := OpenCache(filepath.Join(dir, "missing", "cache.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Put("k", 1); err == nil {
		t.Error("writing into a missing directory should be an error")
	}
	if id, ok := c.Get("k"); !ok || id != 1 {
		t.Error("a failed write should still cache in memory")
	}
}

func TestSearchSurvivesCacheWriteFailure(t *testing.T) {
	al := &fakeAniList{results: []anilist.Media{{ID: 21, Format: "TV", Year: 1999, Titles: []string{"One Piece"}}}}
	s := newSyncer(t, al)
	cache, err := OpenCache(filepath.Join(t.TempDir(), "missing", "cache.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.Cache = cache
	e := episode("", "One Piece", 1, 2)
	e.Metadata.OriginallyAvailableAt = "1999-10-27"
	handle(t, s, e)
	if len(al.saves) != 1 || al.saves[0].MediaID != 21 {
		t.Errorf("saves = %+v", al.saves)
	}
}

func TestRateUsesAirYear(t *testing.T) {
	al := &fakeAniList{
		results: []anilist.Media{
			{ID: 120, Format: "TV", Year: 2001, EndYear: 2001, Titles: []string{"Fruits Basket"}},
			{ID: 105334, Format: "TV", Year: 2019, EndYear: 2019, Titles: []string{"Fruits Basket"}},
		},
		media: map[int]*anilist.Media{120: {ID: 120, Entry: &anilist.Entry{Progress: 26}}},
	}
	s := newSyncer(t, al)
	handle(t, s, rating("show", plex.Metadata{GUID: "plex://show/eeeeeeeeeeeeeeeeeeeeeeee", Title: "Fruits Basket", Year: 2001, UserRating: 8}))
	if want := []anilist.Update{{MediaID: 120, Score: 80}}; !reflect.DeepEqual(al.saves, want) {
		t.Errorf("saves = %+v, want %+v", al.saves, want)
	}
}
