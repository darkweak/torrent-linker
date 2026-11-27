//go:build integration

package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"torrentlinker/internal/bencode"
	"torrentlinker/internal/library"
	"torrentlinker/internal/meta"
	"torrentlinker/internal/store"
	"torrentlinker/internal/testutil"
)

// fakeC411 serves category options and records drafts.
type fakeC411 struct {
	*httptest.Server
	mu     sync.Mutex
	drafts []map[string]any
}

func newFakeC411(t *testing.T) *fakeC411 {
	f := &fakeC411{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer drafts-key" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/categories/") && strings.HasSuffix(r.URL.Path, "/options"):
			w.Write([]byte(`{"data":[{"id":1,"name":"Langue","isRequired":true,"allowsMultiple":false,"values":[{"id":10,"value":"Français (VFF)"},{"id":11,"value":"MULTI"}]},
			{"id":2,"name":"Qualité","isRequired":false,"allowsMultiple":false,"values":[{"id":20,"value":"1080p (Full HD)"},{"id":21,"value":"720p"}]},
			{"id":3,"name":"Format","isRequired":false,"allowsMultiple":true,"values":[{"id":30,"value":"EPUB"},{"id":31,"value":"PDF"}]}]}`))
		case r.URL.Path == "/api/user/drafts" && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			var body map[string]any
			json.Unmarshal(b, &body)
			f.mu.Lock()
			f.drafts = append(f.drafts, body)
			n := len(f.drafts)
			f.mu.Unlock()
			w.Write([]byte(`{"data":{"id":` + string(rune('0'+n)) + `00}}`))
		case r.URL.Path == "/api/torrents/by-tmdb":
			w.Write([]byte(`{"data":[]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	return f
}

func TestUploadFlow(t *testing.T) {
	qb := os.Getenv("TL_IT_QBIT")
	if qb == "" {
		t.Skip("TL_IT_QBIT requis")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg requis")
	}
	root := filepath.Join(os.Getenv("TL_IT_DATA"), "upload-"+time.Now().Format("150405"))
	lib := filepath.Join(root, "films")
	movie := filepath.Join(lib, "Mon Film Maison (2024)")
	os.MkdirAll(movie, 0o755)
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=24", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "3", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "3000k", "-c:a", "eac3", "-ac", "6", "-metadata:s:a:0", "language=fra",
		filepath.Join(movie, "Mon.Film.Maison.2024.1080p.WEB-DL.x264-MAISON.mkv")).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	os.WriteFile(filepath.Join(movie, "notes.nfo"), []byte("local nfo"), 0o644)
	books := filepath.Join(root, "livres")
	os.MkdirAll(books, 0o755)
	os.WriteFile(filepath.Join(books, "Jules Verne - Vingt mille lieues.epub"), testutil.Random(50_000), 0o644)

	ix := testutil.NewFakeIndexer("k") // knows nothing: every item stays an orphan
	defer ix.Close()
	c411 := newFakeC411(t)
	defer c411.Close()

	st, err := store.Open(filepath.Join(root, "config", "tl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SaveFolder(&store.Folder{Path: lib, Depth: 1, Kind: library.Movie, Enabled: true})
	st.SaveFolder(&store.Folder{Path: books, Depth: 1, Kind: library.Ebook, Enabled: true})
	st.SaveClient(&store.Client{Name: "qb", Kind: "qbittorrent", URL: qb, Layout: "auto", Enabled: true})
	ixRow := &store.Indexer{Name: "C411", URL: ix.URL + "/api", APIKey: "k", Enabled: true, MinInterval: 0.05}
	st.SaveIndexer(ixRow)
	s := DefaultSettings()
	s.LinkDir = filepath.Join(root, "links")
	st.Set("engine", s)
	st.Set("upload", UploadSettings{Enabled: true, IndexerID: ixRow.ID, APIBase: c411.URL, AutoPrepare: true})
	st.Set("upload.secrets", UploadSecrets{Announce: "https://tracker.fake.test/announce/passkey123", APIKey: "drafts-key"})

	e := New(st, filepath.Join(root, "config"), slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); e.Stop() }()
	e.Start(ctx)

	// 1. both orphans get an upload prepared in the background
	var ups []store.Upload
	for i := 0; i < 90 && len(ups) < 2; i++ {
		time.Sleep(time.Second)
		if i%5 == 0 {
			e.PrepareUploadsNow()
		}
		ups, _ = st.Uploads(`1=1 ORDER BY u.id`)
	}
	if len(ups) != 2 {
		t.Fatalf("expected 2 prepared uploads, got %d", len(ups))
	}
	var film, book store.Upload
	for _, u := range ups {
		t.Logf("upload %q status=%s refusals=%v options=%v", u.Name, u.Status, u.Refusals, u.Options)
		if u.Category == 1 {
			film = u
		} else {
			book = u
		}
	}
	if film.Name != "Mon.Film.Maison.2024.VFF.1080p.WEB-DL.EAC3.5.1.x264-MAISON" || film.Status != store.UpReady {
		t.Fatalf("film: %q %s %v", film.Name, film.Status, film.Refusals)
	}
	if film.Options[1][0] != 10 || film.Options[2][0] != 20 {
		t.Fatalf("options not pre-filled: %v", film.Options)
	}
	if book.Name != "Vingt.Mille.Lieues.Jules.Verne.FRENCH.EPUB-NOTAG" || book.Category != 2 {
		t.Fatalf("book: %q", book.Name)
	}
	// the user sets the required option of the book, then edits its description
	desc := book.Description + "\\nMon résumé."
	if _, err := e.UpdateUpload(ctx, book.ID, UploadPatch{Options: map[int][]int{1: {10}, 3: {30}}, Description: &desc}); err != nil {
		t.Fatal(err)
	}

	// 2. send both: torrent made, draft saved, torrent seeded from the local files
	for _, id := range []int64{film.ID, book.ID} {
		if err := e.SendUpload(id); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		cands, _ := st.Candidates(`c.key LIKE 'upload:%' AND c.status='seeding'`)
		if len(cands) == 2 {
			break
		}
		time.Sleep(time.Second)
	}
	cands, _ := st.Candidates(`c.key LIKE 'upload:%'`)
	for _, c := range cands {
		t.Logf("seed %s -> %s (%s)", c.Title, c.Status, c.Reason)
		if c.Status != store.CandSeeding {
			t.Errorf("%s not seeding: %s %s", c.Title, c.Status, c.Reason)
		}
	}
	acts, _ := st.Activity(30, 0)
	for _, act := range slices.Backward(acts) {
		t.Logf("[%s] %s", act.Level, act.Message)
	}
	// 3. the drafts C411 received
	c411.mu.Lock()
	drafts := c411.drafts
	c411.mu.Unlock()
	if len(drafts) != 2 {
		t.Fatalf("%d drafts", len(drafts))
	}
	for _, d := range drafts {
		raw, _ := base64.StdEncoding.DecodeString(d["torrentFileData"].(string))
		m, err := meta.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		v, _, _ := bencode.Decode(raw)
		info := v.(bencode.Dict)["info"].(bencode.Dict)
		if info["source"] != "C411" || !m.Private || m.Announce[0] != "https://tracker.fake.test/announce/passkey123" || !strings.HasPrefix(m.Name, d["name"].(string)) {
			t.Errorf("torrent: %+v source=%v", m.Name, info["source"])
		}
		nfo, _ := base64.StdEncoding.DecodeString(d["nfoFileData"].(string))
		t.Logf("draft %v cat=%v/%v options=%v nfo=%d bytes mediainfo=%v", d["name"], d["categoryId"], d["subcategoryId"], d["options"], len(nfo), d["mediainfo"] != nil)
		if d["categoryId"].(float64) == 1 {
			if d["mediainfo"] == nil || !strings.Contains(string(nfo), "Complete name") || d["options"].(map[string]any)["1"].(float64) != 10 {
				t.Errorf("video draft incomplete")
			}
		} else if !strings.Contains(d["description"].(string), "Mon résumé.") {
			t.Errorf("edited description lost")
		}
	}
	// the library files are untouched
	if _, err := os.Stat(filepath.Join(movie, "Mon.Film.Maison.2024.1080p.WEB-DL.x264-MAISON.mkv")); err != nil {
		t.Fatal(err)
	}
	cs := e.reseedClient()
	for _, c := range cands {
		cs.c.Remove(context.Background(), c.InfoHash)
	}
}
