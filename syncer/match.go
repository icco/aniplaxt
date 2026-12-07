package syncer

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"go.icco.me/aniplaxt/anilist"
)

var yearSuffix = regexp.MustCompile(`\s*\(\d{4}\)\s*$`)

// searchTitle strips the year Plex appends to disambiguate titles.
func searchTitle(title string) string {
	return strings.TrimSpace(yearSuffix.ReplaceAllString(title, ""))
}

// clean reduces a title to lowercase letters and digits for comparison.
func clean(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func roman(n int) string {
	values := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	symbols := []string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	var b strings.Builder
	for i, v := range values {
		for n >= v {
			b.WriteString(symbols[i])
			n -= v
		}
	}
	return b.String()
}

func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

// wanted returns the cleaned titles an AniList entry may carry for a season
// of a Plex show, following the names PlexAniSync tries.
func wanted(title string, season int) map[string]bool {
	if season <= 1 {
		return map[string]bool{clean(title): true}
	}
	out := map[string]bool{}
	for _, t := range []string{
		fmt.Sprintf("%s %s", title, roman(season)),
		fmt.Sprintf("%s season %d", title, season),
		fmt.Sprintf("%s part %d", title, season),
		fmt.Sprintf("%s %d", title, season),
		fmt.Sprintf("%s %s season", title, ordinal(season)),
		fmt.Sprintf("%s %s thread", title, ordinal(season)),
	} {
		out[clean(t)] = true
	}
	return out
}

// bestMatch picks the search result for a season of a Plex title, or zero
// when none has a matching name. airYear is when the watched item aired: an
// entry has to have been airing then, which keeps a live-action show from
// matching an older anime of the same name, and the most recent such entry
// wins, which separates a remake from the original.
func bestMatch(results []anilist.Media, title string, season, airYear int, movie bool) int {
	want := wanted(title, season)
	if want[""] {
		return 0
	}
	best := anilist.Media{}
	for _, m := range results {
		if movie != (m.Format == "MOVIE") || !named(m, want) {
			continue
		}
		if airYear > 0 && (m.Year > airYear || (m.EndYear > 0 && airYear > m.EndYear+1)) {
			continue
		}
		if best.ID == 0 || m.Year > best.Year {
			best = m
		}
	}
	return best.ID
}

func named(m anilist.Media, want map[string]bool) bool {
	for _, t := range m.Titles {
		if want[clean(t)] {
			return true
		}
	}
	return false
}
