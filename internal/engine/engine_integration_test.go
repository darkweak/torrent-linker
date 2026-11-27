//go:build integration

// End-to-end: library -> fake Torznab -> match -> reseed into a live client ->
// verification -> seeding, all in the background.
//
//	TL_IT_QBIT=http://127.0.0.1:8080 TL_IT_TRANSMISSION=http://127.0.0.1:9091 TL_IT_DELUGE=http://127.0.0.1:8112 \
//	TL_IT_DATA=/tmp/it/data go test -tags integration ./internal/engine/
package engine

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"torrentlinker/internal/library"
	"torrentlinker/internal/store"
	"torrentlinker/internal/testutil"
)

func TestEndToEnd(t *testing.T) {
	for kind, env := range map[string]string{"qbittorrent": "TL_IT_QBIT", "transmission": "TL_IT_TRANSMISSION", "deluge": "TL_IT_DELUGE"} {
		u := os.Getenv(env)
		if u == "" {
			continue
		}
		t.Run(kind, func(t *testing.T) { endToEnd(t, kind, u) })
	}
}

func endToEnd(t *testing.T, kind, url string) {
	root := filepath.Join(os.Getenv("TL_IT_DATA"), "e2e-"+kind+"-"+time.Now().Format("150405"))
	lib := filepath.Join(root, "library")
	links := filepath.Join(root, "links")
	os.MkdirAll(lib, 0o755)
	write := func(rel string, data []byte) {
		p := filepath.Join(lib, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, data, 0o644)
	}
	ix := testutil.NewFakeIndexer("secret")
	defer ix.Close()
	announce := "https://tracker.fake.test/announce/passkey"

	// 1. full match, different names (rename or links needed)
	movie := testutil.Random(700_000)
	write("Matrix (1999)/The Matrix 1999 1080p.mkv", movie)
	write("Matrix (1999)/movie.nfo", []byte("{imdb-tt0133093}"))
	ix.Add(testutil.FakeTorrent{Title: "The.Matrix.1999.1080p.BluRay-GRP", IMDb: "tt0133093", Size: 700_000 + 40,
		Data: testutil.Torrent("The.Matrix.1999.1080p.BluRay-GRP", 32768, announce, []string{"the.matrix.1999.1080p.bluray-grp.mkv", "grp.nfo"}, [][]byte{movie, []byte("nfo from the release group text!!!!!!!!!")})})
	// 2. same size but different data: must be rejected locally, never added
	fake := testutil.Random(500_000)
	write("Other Film 2005.mkv", testutil.Random(500_000))
	ix.Add(testutil.FakeTorrent{Title: "Other.Film.2005.720p", Keywords: []string{"other film"}, Size: 500_000,
		Data: testutil.Torrent("Other.Film.2005.720p", 32768, announce, []string{"other.film.2005.mkv"}, [][]byte{fake})})
	// 3. identical layout: added directly
	ep := testutil.Random(400_000)
	write("Show.S01E01.720p.WEB/Show.S01E01.720p.WEB.mkv", ep)
	ix.Add(testutil.FakeTorrent{Title: "Show.S01E01.720p.WEB", Keywords: []string{"show"}, Size: 400_000,
		Data: testutil.Torrent("Show.S01E01.720p.WEB", 32768, announce, []string{"Show.S01E01.720p.WEB.mkv"}, [][]byte{ep})})

	// 4. partial: a season pack of which 2 of 3 episodes are here (needs approval)
	e1, e2, e3 := testutil.Random(300_000), testutil.Random(310_000), testutil.Random(90_000)
	write("Serie.S02.MULTi.1080p/Serie.S02E01.mkv", e1)
	write("Serie.S02.MULTi.1080p/Serie.S02E02.mkv", e2)
	ix.Add(testutil.FakeTorrent{Title: "Serie.S02.MULTi.1080p-TEAM", Keywords: []string{"serie"}, Size: 700_000,
		Data: testutil.Torrent("Serie.S02.MULTi.1080p-TEAM", 32768, announce, []string{"Serie.S02E01.mkv", "Serie.S02E02.mkv", "Serie.S02E03.mkv"}, [][]byte{e1, e2, e3})})

	st, err := store.Open(filepath.Join(root, "config", "tl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SaveFolder(&store.Folder{Path: lib, Depth: 1, Kind: library.Movie, Enabled: true})
	pass := ""
	if kind == "deluge" {
		pass = "deluge"
	}
	st.SaveClient(&store.Client{Name: kind, Kind: kind, URL: url, Password: pass, Layout: "auto", Enabled: true})
	st.SaveIndexer(&store.Indexer{Name: "Fake", URL: ix.URL + "/api", APIKey: "secret", Enabled: true, MinInterval: 0.05})
	s := DefaultSettings()
	s.LinkDir = links
	s.ClientRefreshSec = 15
	s.SearchPartial = true
	st.Set("engine", s)

	e := New(st, filepath.Join(root, "config"), slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); e.Stop() }()
	e.Start(ctx)

	deadline := time.Now().Add(90 * time.Second)
	var cands []store.Candidate
	for time.Now().Before(deadline) {
		cands, _ = st.Candidates(`1=1 ORDER BY c.id`)
		done := 0
		for _, c := range cands {
			if c.Status == store.CandSeeding || c.Status == store.CandRejected {
				done++
			}
		}
		for _, c := range cands {
			if c.Status == store.CandReview {
				if err := e.Accept(c.ID); err != nil {
					t.Error(err)
				}
			}
			if c.Status == store.CandPartialOK {
				done++
			}
		}
		if done >= 4 {
			break
		}
		time.Sleep(time.Second)
	}
	status := map[string]string{}
	for _, c := range cands {
		status[c.Title] = c.Status + " / " + c.Reason
		t.Logf("%s -> %s (%s)", c.Title, c.Status, c.Reason)
	}
	acts, _ := st.Activity(50, 0)
	for _, act := range slices.Backward(acts) {
		t.Logf("[%s] %s", act.Level, act.Message)
	}
	expect := map[string]string{"The.Matrix.1999.1080p.BluRay-GRP": store.CandSeeding, "Other.Film.2005.720p": store.CandRejected, "Show.S01E01.720p.WEB": store.CandSeeding,
		"Serie.S02.MULTi.1080p-TEAM": store.CandPartialOK}
	for title, want := range expect {
		if got := status[title]; len(got) < len(want) || got[:len(want)] != want {
			t.Errorf("%s: got %q, want %s", title, got, want)
		}
	}
	// every reseeded item is now seeded on the indexer
	time.Sleep(2 * time.Second)
	e.Refresh()
	time.Sleep(3 * time.Second)
	items, _ := st.AllItems(false)
	for _, it := range items {
		t.Logf("item %s state=%s covered=%v", filepath.Base(it.Path), it.State, it.Covered)
	}
	// original files untouched
	if b, _ := os.ReadFile(filepath.Join(lib, "Matrix (1999)/The Matrix 1999 1080p.mkv")); len(b) != len(movie) {
		t.Fatal("library file changed")
	}
	// clean up the client
	cs := e.reseedClient()
	for _, c := range cands {
		if c.InfoHash != "" {
			cs.c.Remove(context.Background(), c.InfoHash)
		}
	}
	if n := ix.Grabs.Load(); n > 4 {
		t.Errorf("%d .torrent downloads, expected at most 4", n)
	}
}
