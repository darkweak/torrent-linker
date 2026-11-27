package testutil

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
)

// FakeTorrent is a release served by FakeIndexer.
type FakeTorrent struct {
	Title    string
	Data     []byte // .torrent
	Size     int64
	Keywords []string // any of them in q selects it
	IMDb     string
}

// FakeIndexer is a minimal Torznab server.
type FakeIndexer struct {
	*httptest.Server
	mu       sync.Mutex
	Torrents []FakeTorrent
	Searches atomic.Int32
	Grabs    atomic.Int32
	Key      string
	BaseURL  string // overrides the test server's URL in links
}

func NewFakeIndexer(key string) *FakeIndexer {
	f := &FakeIndexer{Key: key}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *FakeIndexer) Add(t FakeTorrent) {
	f.mu.Lock()
	f.Torrents = append(f.Torrents, t)
	f.mu.Unlock()
}

func (f *FakeIndexer) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("apikey") != f.Key {
		w.WriteHeader(401)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/dl/") {
		f.Grabs.Add(1)
		var i int
		fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/dl/"), "%d", &i)
		f.mu.Lock()
		defer f.mu.Unlock()
		if i < 0 || i >= len(f.Torrents) {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		w.Write(f.Torrents[i].Data)
		return
	}
	switch r.URL.Query().Get("t") {
	case "caps":
		w.Write([]byte(`<?xml version="1.0"?><caps><searching><search available="yes" supportedParams="q"/>
<movie-search available="yes" supportedParams="q,imdbid"/><tv-search available="yes" supportedParams="q,season,ep"/></searching>
<categories><category id="2000" name="Movies"/><category id="5000" name="TV"/><category id="8000" name="Other"/></categories></caps>`))
		return
	}
	f.Searches.Add(1)
	q := strings.ToLower(r.URL.Query().Get("q"))
	imdb := r.URL.Query().Get("imdbid")
	var b strings.Builder
	base := f.BaseURL
	if base == "" {
		base = f.URL
	}
	b.WriteString(`<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>`)
	f.mu.Lock()
	for i, t := range f.Torrents {
		hit := imdb != "" && strings.TrimPrefix(t.IMDb, "tt") == imdb
		for _, k := range t.Keywords {
			if q != "" && strings.Contains(q, strings.ToLower(k)) {
				hit = true
			}
		}
		if !hit {
			continue
		}
		fmt.Fprintf(&b, `<item><title>%s</title><guid>%s/details/%d</guid><link>%s/dl/%d</link><size>%d</size>
<torznab:attr name="seeders" value="%d"/></item>`, html.EscapeString(t.Title), base, i, base, i, t.Size, 10+i)
	}
	f.mu.Unlock()
	b.WriteString(`</channel></rss>`)
	w.Write([]byte(b.String()))
}
