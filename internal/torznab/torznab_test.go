package torznab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const capsXML = `<?xml version="1.0"?><caps><searching>
<search available="yes" supportedParams="q"/>
<movie-search available="yes" supportedParams="q,imdbid"/>
<tv-search available="yes" supportedParams="q,season,ep"/>
</searching><categories><category id="2000" name="Movies"><subcat id="2040" name="HD"/></category>
<category id="5000" name="TV"/></categories></caps>`

const resultsXML = `<?xml version="1.0"?><rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>
<item><title>The.Matrix.1999.1080p</title><guid>https://ix/t/1</guid><link>https://ix/dl/1</link>
<pubDate>Mon, 02 Jan 2006 15:04:05 -0700</pubDate><size>123</size>
<torznab:attr name="seeders" value="12"/><torznab:attr name="peers" value="15"/>
<torznab:attr name="infohash" value="ABCDEF"/><torznab:attr name="category" value="2040"/></item>
</channel></rss>`

func TestCapsResultsAndQueries(t *testing.T) {
	caps, err := ParseCaps([]byte(capsXML))
	if err != nil || !caps.Modes[ModeMovie]["imdbid"] || caps.Categories[2040] == "" {
		t.Fatalf("%+v %v", caps, err)
	}
	if cats := DefaultCategories("movie", caps); len(cats) != 2 {
		t.Fatalf("cats %v", cats)
	}
	res, err := ParseResults([]byte(resultsXML), "ix")
	if err != nil || len(res) != 1 || res[0].Seeders != 12 || res[0].Leechers != 3 || res[0].InfoHash != "abcdef" {
		t.Fatalf("%+v %v", res, err)
	}
	qs := BuildQueries(Subject{Name: "The Matrix (1999) {imdb-tt0133093}", Kind: "movie", IDs: struct{ IMDb, TMDb string }{"tt0133093", ""}}, nil, caps)
	if len(qs) != 2 || qs[0].IMDbID != "0133093" || qs[1].Q != "The Matrix 1999" {
		t.Fatalf("%+v", qs)
	}
	qs = BuildQueries(Subject{Name: "Show.S02E05.mkv", SingleFile: true, Kind: "series"}, nil, caps)
	if len(qs) != 1 || qs[0].Season != 2 || qs[0].Episode != 5 || qs[0].Q != "Show" {
		t.Fatalf("%+v", qs)
	}
}

func TestRetryAfterAndPacing(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(resultsXML))
	}))
	defer srv.Close()
	c := New(Config{Name: "t", URL: srv.URL + "/api", APIKey: "k", MinInterval: 10 * time.Millisecond}, "", nil)
	_, err := c.Search(context.Background(), Query{Q: "x"})
	if _, ok := err.(*RateLimited); !ok {
		t.Fatalf("expected rate limit, got %v", err)
	}
	start := time.Now()
	if _, err := c.Search(context.Background(), Query{Q: "x"}); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatal("Retry-After not honoured")
	}
}
