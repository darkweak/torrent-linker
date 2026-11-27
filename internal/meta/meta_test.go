package meta

import (
	"crypto/sha1"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"torrentlinker/internal/bencode"
)

// Build creates a .torrent for test data: files are (path inside torrent, content).
func Build(name string, pieceLen int, files [][2]string) []byte {
	var all []byte
	var list []any
	for _, f := range files {
		all = append(all, f[1]...)
		parts := []any{}
		for p := range strings.SplitSeq(f[0], "/") {
			parts = append(parts, p)
		}
		list = append(list, bencode.Dict{"length": int64(len(f[1])), "path": parts})
	}
	var pieces []byte
	for i := 0; i < len(all); i += pieceLen {
		h := sha1.Sum(all[i:min(i+pieceLen, len(all))])
		pieces = append(pieces, h[:]...)
	}
	info := bencode.Dict{"name": name, "piece length": int64(pieceLen), "pieces": string(pieces), "files": list, "private": int64(1)}
	return bencode.Encode(bencode.Dict{"announce": "https://tracker.example/announce/abc", "info": info})
}

func TestParseAndVerify(t *testing.T) {
	a := string(make([]byte, 100))
	b := "hello world, this is file b with some content!!"
	data := Build("Pack", 32, [][2]string{{"a.bin", a}, {"b.txt", b}})
	tor, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(tor.Files) != 2 || tor.Files[1].Path != "Pack/b.txt" || tor.Files[1].Offset != 100 || !tor.Private {
		t.Fatalf("%+v", tor.Files)
	}
	if hosts := tor.TrackerHosts(); len(hosts) != 1 || hosts[0] != "tracker.example" {
		t.Fatalf("hosts %v", hosts)
	}
	within := tor.PiecesWithin(map[string]bool{"Pack/a.bin": true})
	if len(within) != 3 { // 0..95 inside a (pieces 0,1,2); piece 3 spans a and b
		t.Fatalf("within=%v", within)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.bin"), []byte(a), 0o644)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte(b), 0o644)
	resolve := func(p string) string { return filepath.Join(dir, filepath.Base(p)) }
	all := tor.PiecesWithin(map[string]bool{"Pack/a.bin": true, "Pack/b.txt": true})
	if bad, err := tor.VerifyPieces(all, resolve, nil); err != nil || bad != -1 {
		t.Fatalf("bad=%d err=%v", bad, err)
	}
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("HELLO world, this is file b with some content!!"), 0o644)
	if bad, _ := tor.VerifyPieces(all, resolve, nil); bad != 3 {
		t.Fatalf("expected piece 3 to fail, got %d", bad)
	}
}
