package release

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		in         string
		title      string
		year, s, e int
		pack       bool
	}{
		{"The.Matrix.1999.1080p.BluRay.x264-GRP", "The Matrix", 1999, 0, 0, false},
		{"Blade Runner 2049 (2017) {imdb-tt1856101}", "Blade Runner 2049", 2017, 0, 0, false},
		{"Show.Name.S02E05.720p.WEB-DL", "Show Name", 0, 2, 5, false},
		{"Show Name - Saison 3", "Show Name", 0, 3, 0, true},
		{"Show.Name.S01.MULTi.1080p", "Show Name", 0, 1, 0, true},
		{"2012.2009.1080p", "2012", 2009, 0, 0, false},
		{"Kaamelott Intégrale", "Kaamelott", 0, 0, 0, true},
	}
	for _, c := range cases {
		got := Parse(c.in)
		if got.Title != c.title || got.Year != c.year || got.Season != c.s || got.Episode != c.e || got.Pack != c.pack {
			t.Errorf("Parse(%q) = %+v", c.in, got)
		}
	}
}

func TestEpisodeAndIDs(t *testing.T) {
	if !IsEpisode("Show.S01E02.mkv", false) || IsEpisode("Show.S01E02.nfo", false) || !IsSeason("Show S01") {
		t.Fatal("episode/season detection")
	}
	ids := FindIDs("Movie {imdb-tt0211915} tmdbid-123", nil)
	if ids.IMDb != "tt0211915" || ids.TMDb != "123" {
		t.Fatalf("%+v", ids)
	}
	if q := NameQuery("My.Movie.[GRP].2010.mkv", true); q != "My Movie 2010" {
		t.Fatalf("NameQuery = %q", q)
	}
}
