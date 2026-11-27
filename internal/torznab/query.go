package torznab

import (
	"sort"
	"strings"

	"torrentlinker/internal/release"
)

// Newznab standard category ranges per content kind; the indexer's caps say
// which ids actually exist.
var categoryRanges = map[string][][2]int{
	"movie":    {{2000, 3000}},
	"series":   {{5000, 6000}},
	"music":    {{3000, 4000}},
	"ebook":    {{7000, 8000}},
	"game":     {{1000, 2000}, {4050, 4060}},
	"3d-model": {{8000, 9000}},
}

var modeByKind = map[string]Mode{"movie": ModeMovie, "series": ModeTV, "music": ModeMusic, "ebook": ModeBook}

// DefaultCategories picks the caps categories within the kind's standard ranges.
func DefaultCategories(kind string, caps *Caps) []int {
	ranges, ok := categoryRanges[kind]
	if !ok || caps == nil {
		return nil
	}
	var out []int
	for id := range caps.Categories {
		for _, r := range ranges {
			if id >= r[0] && id < r[1] {
				out = append(out, id)
			}
		}
	}
	sort.Ints(out)
	return out
}

// Subject is what to search for.
type Subject struct {
	Name       string // the item's file or folder name
	SingleFile bool
	Kind       string
	IDs        release.IDs
	Override   string // a user-provided query
}

// BuildQueries returns the searches to try in order: by id first when the
// indexer supports it, then by name.
func BuildQueries(s Subject, categories []int, caps *Caps) []Query {
	mode, ok := modeByKind[s.Kind]
	if !ok {
		mode = ModeSearch
	}
	allows := func(m Mode, p string) bool {
		if caps == nil {
			return m == ModeSearch && p == "q"
		}
		return caps.Modes[m][p]
	}
	if caps != nil {
		if _, ok := caps.Modes[mode]; !ok {
			mode = ModeSearch
		}
	} else {
		mode = ModeSearch
	}
	title := release.NameQuery(s.Name, s.SingleFile)
	season, episode := 0, 0
	if s.Kind == "movie" || s.Kind == "series" {
		name := s.Name
		if s.SingleFile {
			name = release.StripExt(name)
		}
		info := release.Parse(name)
		if info.Title != "" {
			title = info.Title
		}
		if s.Kind == "movie" && info.Year > 0 {
			title = title + " " + itoa(info.Year)
		}
		if s.Kind == "series" {
			season, episode = info.Season, info.Episode
		}
	}
	if s.Override != "" {
		title = s.Override
	}
	var qs []Query
	sp, ep := 0, 0
	if allows(mode, "season") {
		sp = season
	}
	if allows(mode, "ep") {
		ep = episode
	}
	if s.Override == "" && (mode == ModeMovie || mode == ModeTV) {
		imdb, tmdb := "", ""
		if s.IDs.IMDb != "" && allows(mode, "imdbid") {
			imdb = strings.TrimPrefix(s.IDs.IMDb, "tt")
		} else if s.IDs.TMDb != "" && allows(mode, "tmdbid") {
			tmdb = s.IDs.TMDb
		}
		if imdb != "" || tmdb != "" {
			qs = append(qs, Query{Mode: mode, Categories: categories, IMDbID: imdb, TMDbID: tmdb, Season: sp, Episode: ep})
		}
	}
	if mode == ModeSearch {
		sp, ep = 0, 0
		if s.Kind == "series" && season > 0 {
			// plain search cannot filter by season: put it in the text
			if episode > 0 {
				title += " S" + pad2(season) + "E" + pad2(episode)
			} else {
				title += " S" + pad2(season)
			}
		}
	}
	qs = append(qs, Query{Mode: mode, Q: title, Categories: categories, Season: sp, Episode: ep})
	return qs
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}
