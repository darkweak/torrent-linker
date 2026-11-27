package upload

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"torrentlinker/internal/bencode"
	"torrentlinker/internal/match"
	"torrentlinker/internal/mediainfo"
	"torrentlinker/internal/meta"
)

func write(t *testing.T, root, rel string, data []byte) {
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, item string) map[string]int64 {
	files := map[string]int64{}
	base := filepath.Dir(item)
	filepath.Walk(item, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(base, p)
			files[filepath.ToSlash(rel)] = info.Size()
		}
		return nil
	})
	return files
}

func ffmpeg(t *testing.T, args ...string) {
	if _, err := exec.LookPath("ffmpeg"); err != nil || !mediainfo.Available() {
		t.Skip("ffmpeg et mediainfo requis")
	}
	out, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
}

func issues(list []Issue) string {
	var s []string
	for _, i := range list {
		s = append(s, i.Code)
	}
	return strings.Join(s, ",")
}

func TestVideo(t *testing.T) {
	root := t.TempDir()
	item := filepath.Join(root, "Le Film (2010)")
	os.MkdirAll(item, 0o755)
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=24", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000", "-t", "3", "-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "3000k", "-c:a:0", "ac3", "-ac:a:0", "6", "-c:a:1", "aac",
		"-metadata:s:a:0", "language=fra", "-metadata:s:a:1", "language=eng",
		filepath.Join(item, "Le.Film.2010.1080p.BluRay.x264-TEAM.mkv"))
	write(t, root, "Le Film (2010)/sample.mkv", []byte("x"))
	p, err := Prepare(context.Background(), Input{ItemPath: item, Files: scan(t, item), Category: 1, Ignore: match.DefaultIgnore})
	if err != nil {
		t.Fatal(err)
	}
	if p.Sub != 6 || p.Name != "Le.Film.2010.MULTI.VFF.1080p.BluRay.AC3.5.1.x264-TEAM" {
		t.Fatalf("sub=%d name=%q", p.Sub, p.Name)
	}
	if len(p.Files) != 1 || p.Files[0].TorrentPath != p.Name+"/"+p.Name+".mkv" {
		t.Fatalf("files %+v", p.Files)
	}
	if len(p.Refusals) != 0 {
		t.Fatalf("refusals: %v", p.Refusals)
	}
	if !strings.Contains(p.NFO, "Complete name                            : "+p.Name+".mkv") || strings.Contains(p.NFO, root) {
		t.Fatalf("NFO must name the torrent file, never the local path:\n%s", p.NFO)
	}
	if p.Extra["mediainfo"] == nil || !strings.Contains(p.Description, "[b]Audio :[/b] AC3 5.1 FR") {
		t.Fatalf("description:\n%s", p.Description)
	}
	// series default and episode token
	p2, _ := Prepare(context.Background(), Input{ItemPath: item, Files: scan(t, item), Category: 1, Sub: 7, Ignore: match.DefaultIgnore, Title: "Show.S01E02.VFF-X"})
	if p2.Name != "Show.S01E02.VFF-X" || p2.Files[0].TorrentPath != "Show.S01E02.VFF-X/Show.S01E02.VFF-X.mkv" {
		t.Fatalf("override: %+v", p2.Files)
	}
}

func TestVideoRefusals(t *testing.T) {
	root := t.TempDir()
	item := filepath.Join(root, "Clip.2001.720p.WEB-DL-WAWA.mkv")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=24", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-metadata:s:a:0", "language=eng", item)
	p, err := Prepare(context.Background(), Input{ItemPath: item, Files: scan(t, item), Category: 1, Ignore: match.DefaultIgnore})
	if err != nil {
		t.Fatal(err)
	}
	got := issues(p.Refusals)
	if !strings.Contains(got, "banned-team") || !strings.Contains(got, "no-french") {
		t.Fatalf("refusals: %s", got)
	}
	if !strings.Contains(issues(p.Warnings), "web-platform") {
		t.Fatalf("warnings: %s", issues(p.Warnings))
	}
	if p.Files[0].TorrentPath != p.Name+".mkv" {
		t.Fatalf("single file: %+v", p.Files)
	}
}

func TestAudio(t *testing.T) {
	root := t.TempDir()
	item := filepath.Join(root, "Daft Punk - Discovery (2001) [éd. remasterisée]") // non-ASCII path: needs a UTF-8 locale
	os.MkdirAll(item, 0o755)
	for i, title := range []string{"One More Time", "Aerodynamic"} {
		ffmpeg(t, "-f", "lavfi", "-i", "sine=frequency=500:duration=2", "-c:a", "libmp3lame", "-b:a", "320k",
			"-metadata", "artist=Daft Punk", "-metadata", "album=Discovery", "-metadata", "date=2001",
			"-metadata", "track="+string(rune('1'+i)), "-metadata", "title="+title, filepath.Join(item, string(rune('1'+i))+" - "+title+".mp3"))
	}
	p, err := Prepare(context.Background(), Input{ItemPath: item, Files: scan(t, item), Category: 3, Ignore: match.DefaultIgnore})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Daft.Punk.Discovery.2001.MP3.320kbps-NOTAG" || len(p.Refusals) != 0 {
		t.Fatalf("name %q refusals %v", p.Name, p.Refusals)
	}
	if !strings.Contains(p.NFO, "01. One More Time") || !strings.Contains(p.NFO, "02. Aerodynamic") {
		t.Fatalf("NFO:\n%s", p.NFO)
	}
	if !strings.Contains(p.Files[0].TorrentPath, "Daft.Punk.Discovery.2001.MP3.320kbps-NOTAG/1.-.One.More.Time.mp3") {
		t.Fatalf("files %+v", p.Files)
	}
}

func TestBooksModelsSoftware(t *testing.T) {
	root := t.TempDir()
	write(t, root, "Victor Hugo - Les Misérables.epub", []byte("epub"))
	write(t, root, "Mon Pack/a.stl", []byte("solid a"))
	write(t, root, "Mon Pack/sous dossier/b.stl", []byte("solid bb"))
	write(t, root, "Mon Pack/archive.zip", []byte("zip"))
	write(t, root, "Super App v2.1 (x64)/setup.exe", []byte("MZ"))
	write(t, root, "Super App v2.1 (x64)/Crack/keygen.exe", []byte("MZ"))
	write(t, root, "Jeu Cool/game.exe", []byte("MZ"))
	write(t, root, "Jeu Cool/steam_api64.dll", []byte("MZ"))
	cases := []struct {
		item, name, refusals string
		cat                  int
	}{
		{"Victor Hugo - Les Misérables.epub", "Les.Miserables.Victor.Hugo.FRENCH.EPUB-NOTAG", "", 2},
		{"Mon Pack", "Mon.Pack.NOTAG.[PACK].STL", "archive", 10},
		{"Super App v2.1 (x64)", "Super App 2.1 [Windows FR KEYGEN]", "", 4},
		{"Jeu Cool", "Jeu Cool [Windows - FR][PORTABLE][PREACTIVATED]", "", 5},
	}
	for _, c := range cases {
		item := filepath.Join(root, c.item)
		p, err := Prepare(context.Background(), Input{ItemPath: item, Files: scan(t, item), Category: c.cat, Ignore: match.DefaultIgnore})
		if err != nil {
			t.Fatal(err)
		}
		if p.Name != c.name || issues(p.Refusals) != c.refusals {
			t.Errorf("%s: name %q refusals %q", c.item, p.Name, issues(p.Refusals))
		}
		if p.NFO == "" || p.Description == "" {
			t.Errorf("%s: empty NFO or description", c.item)
		}
	}
	p, _ := Prepare(context.Background(), Input{ItemPath: filepath.Join(root, "Mon Pack"), Files: scan(t, filepath.Join(root, "Mon Pack")), Category: 10, Ignore: match.DefaultIgnore})
	want := map[string]bool{"Mon.Pack.NOTAG.[PACK].STL/a.stl": true, "Mon.Pack.NOTAG.[PACK].STL/sous.dossier/b.stl": true, "Mon.Pack.NOTAG.[PACK].STL/archive.zip": true}
	for _, f := range p.Files {
		if !want[f.TorrentPath] {
			t.Errorf("unexpected torrent path %s", f.TorrentPath)
		}
	}
}

func TestCreateTorrent(t *testing.T) {
	root := t.TempDir()
	write(t, root, "A/x.bin", make([]byte, 3<<20+17))
	write(t, root, "A/y.txt", []byte("hello"))
	files := []meta.NewFile{{TorrentPath: "Rel/x.bin", Local: filepath.Join(root, "A/x.bin"), Size: 3<<20 + 17}, {TorrentPath: "Rel/y.txt", Local: filepath.Join(root, "A/y.txt"), Size: 5}}
	data, err := meta.Create(files, []string{"https://t.example/announce/pk"}, "C411", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tor, err := meta.Parse(data)
	if err != nil || tor.PieceLength != 1<<20 || !tor.Private || len(tor.Files) != 2 {
		t.Fatalf("%+v %v", tor, err)
	}
	v, _, _ := bencode.Decode(data)
	if v.(bencode.Dict)["info"].(bencode.Dict)["source"] != "C411" {
		t.Fatal("source missing")
	}
	all := tor.PiecesWithin(map[string]bool{"Rel/x.bin": true, "Rel/y.txt": true})
	bad, err := tor.VerifyPieces(all, func(p string) string {
		return map[string]string{"Rel/x.bin": files[0].Local, "Rel/y.txt": files[1].Local}[p]
	}, nil)
	if err != nil || bad != -1 {
		t.Fatalf("pieces: %d %v", bad, err)
	}
}

func TestOptions(t *testing.T) {
	types := []OptionType{
		{ID: 1, Name: "Langue", Required: true, Values: []OptionValue{{10, "Français (VFF)"}, {11, "MULTI"}, {12, "VOSTFR"}}},
		{ID: 2, Name: "Qualité", Values: []OptionValue{{20, "1080p (Full HD)"}, {21, "720p"}}},
		{ID: 3, Name: "Genre", Multiple: true, Required: true, Values: []OptionValue{{30, "Action"}}},
	}
	chosen := SuggestOptions(types, map[string][]string{"langue": {"MULTI"}, "qualit": {"1080p"}})
	if chosen[1][0] != 11 || chosen[2][0] != 20 {
		t.Fatalf("%v", chosen)
	}
	if m := MissingOptions(types, chosen); len(m) != 1 || !strings.Contains(m[0].Text, "Genre") {
		t.Fatalf("%v", m)
	}
	body := OptionsBody(types, map[int][]int{1: {11}, 3: {30}})
	if body["1"] != 11 || body["3"].([]int)[0] != 30 {
		t.Fatalf("%v", body)
	}
}
