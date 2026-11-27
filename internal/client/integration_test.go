//go:build integration

// Run against live clients:
//
//	TL_IT_QBIT=http://127.0.0.1:8080 TL_IT_TRANSMISSION=http://127.0.0.1:9091 \
//	TL_IT_DELUGE=http://127.0.0.1:8112 TL_IT_DATA=/tmp/it/data go test -tags integration ./internal/client/
package client

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"torrentlinker/internal/meta"
	"torrentlinker/internal/testutil"
)

func live(t *testing.T) map[string]Client {
	out := map[string]Client{}
	for kind, env := range map[string]string{"qbittorrent": "TL_IT_QBIT", "transmission": "TL_IT_TRANSMISSION", "deluge": "TL_IT_DELUGE"} {
		if u := os.Getenv(env); u != "" {
			pass := ""
			if kind == "deluge" {
				pass = "deluge"
			}
			c, err := New(Config{Kind: kind, URL: u, Password: pass})
			if err != nil {
				t.Fatal(err)
			}
			out[kind] = c
		}
	}
	if len(out) == 0 {
		t.Skip("no live client configured")
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 300 {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestLiveClients(t *testing.T) {
	ctx := context.Background()
	for kind, c := range live(t) {
		t.Run(kind, func(t *testing.T) {
			v, err := c.Version(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Log(v)
			base := filepath.Join(os.Getenv("TL_IT_DATA"), kind+"-"+time.Now().Format("150405.000"))
			movie := testutil.Random(300_000)
			os.MkdirAll(filepath.Join(base, "Local Movie"), 0o755)
			os.WriteFile(filepath.Join(base, "Local Movie", "local-name.mkv"), movie, 0o644)
			data := testutil.Torrent("Torrent.Name", 16384, "https://tracker.example/announce",
				[]string{"torrent-name.mkv", "absent.nfo"}, [][]byte{movie, []byte("nfo content that is not here")})
			tor, _ := meta.Parse(data)
			h := tor.InfoHash
			rename := c.CanRename()
			save := base
			if !rename { // same layout as the torrent
				os.MkdirAll(filepath.Join(base, "Torrent.Name"), 0o755)
				os.WriteFile(filepath.Join(base, "Torrent.Name", "torrent-name.mkv"), movie, 0o644)
			}
			if err := c.Add(ctx, data, AddOptions{SavePath: save, Paused: true, Tags: []string{"tl-test"}}); err != nil {
				t.Fatal(err)
			}
			defer c.Remove(ctx, h)
			waitFor(t, "torrent to appear", func() bool { x, _ := c.Torrent(ctx, h); return x != nil })
			if err := c.Add(ctx, data, AddOptions{SavePath: save, Paused: true}); err != ErrAlreadyPresent {
				t.Errorf("duplicate add: %v", err)
			}
			files, err := c.Files(ctx, h)
			if err != nil || len(files) != 2 || files[0].Path != "Torrent.Name/torrent-name.mkv" {
				t.Fatalf("files %+v %v", files, err)
			}
			trackers, _ := c.Trackers(ctx, h)
			t.Logf("trackers=%v", trackers)
			if rename {
				waitFor(t, "settle", func() bool { x, _ := c.Torrent(ctx, h); return x.State == StatePaused })
				if err := c.Rename(ctx, h, "Torrent.Name/torrent-name.mkv", "Local Movie/local-name.mkv"); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "rename", func() bool {
					if !RenamesVisible(c) {
						return true
					}
					f, _ := c.Files(ctx, h)
					return len(f) == 2 && f[0].Path == "Local Movie/local-name.mkv"
				})
			}
			if err := c.SkipFiles(ctx, h, []int{1}); err != nil {
				t.Fatal(err)
			}
			if err := c.Recheck(ctx, h); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			waitFor(t, "check", func() bool {
				x, _ := c.Torrent(ctx, h)
				return x.State != StateChecking && x.State != StateQueued && (x.Progress > 0.95 || time.Since(start) > 15*time.Second)
			})
			x, _ := c.Torrent(ctx, h)
			t.Logf("after check: %+v", *x)
			pieces, _ := c.Pieces(ctx, h)
			if pieces != nil {
				within := tor.PiecesWithin(map[string]bool{"Torrent.Name/torrent-name.mkv": true})
				for _, p := range within {
					if !pieces[p] {
						t.Fatalf("piece %d not verified", p)
					}
				}
			}
			if pieces == nil && x.Progress < 0.95 {
				t.Fatalf("progress %v", x.Progress)
			}
			if err := c.Start(ctx, h); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "seeding", func() bool { x, _ := c.Torrent(ctx, h); return x.State != StatePaused && x.State != StateError })
			if err := c.Remove(ctx, h); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "removal", func() bool { x, _ := c.Torrent(ctx, h); return x == nil })
			if _, err := os.Stat(filepath.Join(base, "Local Movie", "local-name.mkv")); err != nil {
				t.Fatal("data must stay: ", err)
			}
		})
	}
}
