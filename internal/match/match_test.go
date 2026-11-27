package match

import "testing"

func TestFullMatchWithRenames(t *testing.T) {
	local := map[string]int64{
		"My Movie (2010)/My.Movie.2010.1080p.mkv": 1000,
		"My Movie (2010)/My.Movie.2010.nfo":       10,
	}
	torrent := map[string]int64{
		"My.Movie.2010.1080p.BluRay-GRP/my.movie.2010.1080p.bluray-grp.mkv": 1000,
		"My.Movie.2010.1080p.BluRay-GRP/grp.nfo":                            55,
	}
	r, ok := Match(local, torrent, DefaultRules())
	if !ok || !r.Full() {
		t.Fatalf("expected full match, got %+v", r)
	}
	if len(r.Skipped) != 1 || r.Coverage != 1 {
		t.Fatalf("nfo should be skipped: %+v", r)
	}
	if len(r.Renames()) != 1 {
		t.Fatalf("expected one rename: %+v", r.Renames())
	}
}

func TestPartialAndTieBreak(t *testing.T) {
	local := map[string]int64{"S/e01.mkv": 500, "S/e02.mkv": 500}
	torrent := map[string]int64{"Show.S01/Show.S01E02.mkv": 500, "Show.S01/Show.S01E01.mkv": 500, "Show.S01/Show.S01E03.mkv": 500}
	r, ok := Match(local, torrent, DefaultRules())
	if !ok || r.Full() {
		t.Fatalf("expected partial match: %+v", r)
	}
	if r.Pairs["Show.S01/Show.S01E01.mkv"] != "S/e01.mkv" || r.Pairs["Show.S01/Show.S01E02.mkv"] != "S/e02.mkv" {
		t.Fatalf("names should break ties: %+v", r.Pairs)
	}
	if r.Coverage < 0.66 || r.Coverage > 0.67 {
		t.Fatalf("coverage %v", r.Coverage)
	}
	rules := DefaultRules()
	rules.MinPartialCoverage = 0.9
	if _, ok := Match(local, torrent, rules); ok {
		t.Fatal("below coverage must not match")
	}
}

func TestIgnore(t *testing.T) {
	l := IgnoreList(DefaultIgnore)
	for _, p := range []string{"a/Sample/x.mkv", "a/b.NFO", "a/movie-sample.mkv", "a/.pad/1"} {
		if !l.Matches(p) {
			t.Errorf("%s should be ignored", p)
		}
	}
	if l.Matches("a/movie.mkv") {
		t.Error("movie must not be ignored")
	}
}

func TestPlausible(t *testing.T) {
	if !Plausible(1010, 1000, 0.02) || Plausible(1100, 1000, 0.02) || !Plausible(0, 1000, 0.02) {
		t.Fatal("plausibility")
	}
}
