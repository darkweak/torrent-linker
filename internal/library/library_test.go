package library

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func mk(t *testing.T, root string, files ...string) {
	for _, f := range files {
		p := filepath.Join(root, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(f), 0o644)
	}
}

func names(items []Item, root string) []string {
	var out []string
	for _, it := range items {
		rel, _ := filepath.Rel(root, it.Path)
		if it.Within != "" {
			rel += " (pack)"
		}
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

func TestDepthScan(t *testing.T) {
	root := t.TempDir()
	mk(t, root, "Movie A (2001)/a.mkv", "Movie A (2001)/a.nfo", "loose.mkv", "Artist/Album/01.flac")
	r := Scan(Folder{Path: root, Depth: 1, Kind: Movie}, nil, nil)
	got := names(r.Items, root)
	if len(got) != 3 || got[0] != "Artist" || got[1] != "Movie A (2001)" || got[2] != "loose.mkv" {
		t.Fatalf("%v", got)
	}
	for _, it := range r.Items {
		if filepath.Base(it.Path) == "Movie A (2001)" {
			if it.Files["Movie A (2001)/a.mkv"] == 0 || len(it.Files) != 2 {
				t.Fatalf("files %v", it.Files)
			}
		}
	}
	r = Scan(Folder{Path: root, Depth: 2, Kind: Music}, nil, nil)
	if got := names(r.Items, root); len(got) != 4 || got[0] != "Artist/Album" {
		t.Fatalf("depth 2: %v", got)
	}
}

func TestAutoDetection(t *testing.T) {
	root := t.TempDir()
	mk(t, root,
		"Films/Heat (1995)/Heat.mkv", "Films/Heat (1995)/Subs/fr.srt",
		"Séries/Show/Show.S01.1080p/Show.S01E01.mkv", "Séries/Show/Show.S01.1080p/Show.S01E02.mkv",
		"Divers/notes.txt")
	r := Scan(Folder{Path: root, Depth: Auto, Kind: Series}, nil, nil)
	got := names(r.Items, root)
	want := []string{"Films/Heat (1995)", "Séries/Show/Show.S01.1080p", "Séries/Show/Show.S01.1080p/Show.S01E01.mkv (pack)", "Séries/Show/Show.S01.1080p/Show.S01E02.mkv (pack)"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

type memCache map[string]string

func (m memCache) Lookup(p, sig string) (map[string]int64, bool) {
	if m[p] == sig {
		return map[string]int64{"cached": 1}, true
	}
	return nil, false
}

func TestSignatureCache(t *testing.T) {
	root := t.TempDir()
	mk(t, root, "A/x.mkv")
	r := Scan(Folder{Path: root, Depth: 1}, nil, nil)
	cache := memCache{r.Items[0].Path: r.Items[0].Signature}
	r2 := Scan(Folder{Path: root, Depth: 1}, cache, nil)
	if r2.Items[0].Files["cached"] != 1 {
		t.Fatal("unchanged folder should come from the cache")
	}
	mk(t, root, "A/new.mkv")
	r3 := Scan(Folder{Path: root, Depth: 1}, cache, nil)
	if len(r3.Items[0].Files) != 2 {
		t.Fatalf("changed folder must be rescanned: %v", r3.Items[0].Files)
	}
}
