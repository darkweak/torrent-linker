package store

import (
	"path/filepath"
	"testing"
)

func TestSearchQueue(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ix := &Indexer{Name: "ix", URL: "https://x/api", Enabled: true}
	st.SaveIndexer(ix)
	a, _, _ := st.UpsertItem(Item{Source: "library", Path: "/l/a", Kind: "movie", Files: map[string]int64{"a/x.mkv": 10}, Size: 10, Signature: "1"})
	b, _, _ := st.UpsertItem(Item{Source: "library", Path: "/l/b", Kind: "movie", Files: map[string]int64{"b/x.mkv": 10}, Size: 10, Signature: "1"})
	c, _, _ := st.UpsertItem(Item{Source: "library", Path: "/l/c", Kind: "movie", Files: map[string]int64{"c/x.mkv": 10}, Size: 10, Signature: "1"})
	for _, id := range []int64{a, b, c} {
		st.EnsureSearch(id, ix.ID)
	}
	st.SetItemCoverage(b, "seeded", []int64{ix.ID}) // covered on this indexer: skipped
	st.SetItemCoverage(c, "partial", []int64{})     // partially seeded: skipped unless forced
	x, ok := st.NextSearch(ix.ID, Now())
	if !ok || x.ItemID != a {
		t.Fatalf("expected item a, got %+v %v", x, ok)
	}
	st.FinishSearch(x, "done", Now()+3600, 0, "")
	if _, ok := st.NextSearch(ix.ID, Now()); ok {
		t.Fatal("nothing else should be due")
	}
	st.ForceSearch(c, []int64{ix.ID})
	if x, ok := st.NextSearch(ix.ID, Now()); !ok || x.ItemID != c {
		t.Fatalf("forced search must run: %+v %v", x, ok)
	}
	// unchanged signature keeps verdicts; a changed one resets them
	st.SaveCandidate(&Candidate{ItemID: a, IndexerID: ix.ID, Key: "k", Title: "t", Status: CandNoMatch})
	if _, changed, _ := st.UpsertItem(Item{Source: "library", Path: "/l/a", Kind: "movie", Files: map[string]int64{"a/x.mkv": 10}, Size: 10, Signature: "1"}); changed {
		t.Fatal("same signature must not count as a change")
	}
	if _, known := st.KnownCandidate(a, ix.ID, "k"); !known {
		t.Fatal("verdict lost")
	}
	st.UpsertItem(Item{Source: "library", Path: "/l/a", Kind: "movie", Files: map[string]int64{"a/x.mkv": 11}, Size: 11, Signature: "2"})
	if _, known := st.KnownCandidate(a, ix.ID, "k"); known {
		t.Fatal("changed files must reset earlier non-matches")
	}
}
