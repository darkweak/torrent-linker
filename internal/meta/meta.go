// Package meta reads .torrent files: infohash, file tree and piece layout, and
// verifies pieces against local data.
package meta

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"torrentlinker/internal/bencode"
)

// File is one file of a torrent; Path is relative to the save path (it starts
// with the torrent's name for multi-file torrents), with forward slashes.
type File struct {
	Path    string
	Size    int64
	Offset  int64 // byte offset in the torrent's concatenated data
	Padding bool  // BEP 47 padding file: never present on disk
}

type Torrent struct {
	InfoHash    string // v1, lower-case hex
	Name        string
	Files       []File // including padding files, in torrent order
	PieceLength int64
	Pieces      [][20]byte
	Announce    []string
	Private     bool
	Data        []byte // the .torrent as received
}

var ErrV2Only = errors.New("torrent v2 pur non supporté (pas de hachage v1)")

// Parse decodes a .torrent file.
func Parse(data []byte) (*Torrent, error) {
	v, infoRaw, err := bencode.Decode(data)
	if err != nil {
		return nil, err
	}
	root, ok := v.(bencode.Dict)
	if !ok || infoRaw == nil {
		return nil, errors.New("fichier .torrent invalide")
	}
	info, _ := root["info"].(bencode.Dict)
	t := &Torrent{Data: data}
	sum := sha1.Sum(infoRaw)
	t.InfoHash = hex.EncodeToString(sum[:])
	t.Name = sanitize(str(info["name.utf-8"], str(info["name"], "")))
	if t.Name == "" {
		return nil, errors.New("torrent sans nom")
	}
	t.PieceLength, _ = info["piece length"].(int64)
	pieces := str(info["pieces"], "")
	if pieces == "" {
		if _, v2 := info["file tree"]; v2 {
			return nil, ErrV2Only
		}
		return nil, errors.New("torrent sans pièces")
	}
	if len(pieces)%20 != 0 || t.PieceLength <= 0 {
		return nil, errors.New("pièces invalides")
	}
	for i := 0; i < len(pieces); i += 20 {
		var h [20]byte
		copy(h[:], pieces[i:i+20])
		t.Pieces = append(t.Pieces, h)
	}
	if p, ok := info["private"].(int64); ok && p == 1 {
		t.Private = true
	}
	if a := str(root["announce"], ""); a != "" {
		t.Announce = append(t.Announce, a)
	}
	if tiers, ok := root["announce-list"].([]any); ok {
		for _, tier := range tiers {
			if list, ok := tier.([]any); ok {
				for _, u := range list {
					if s := str(u, ""); s != "" && !contains(t.Announce, s) {
						t.Announce = append(t.Announce, s)
					}
				}
			}
		}
	}
	var offset int64
	if files, ok := info["files"].([]any); ok {
		for _, f := range files {
			fd, ok := f.(bencode.Dict)
			if !ok {
				return nil, errors.New("liste de fichiers invalide")
			}
			length, _ := fd["length"].(int64)
			parts, _ := fd["path.utf-8"].([]any)
			if len(parts) == 0 {
				parts, _ = fd["path"].([]any)
			}
			segs := []string{t.Name}
			for _, p := range parts {
				segs = append(segs, sanitize(str(p, "")))
			}
			attr := str(fd["attr"], "")
			pad := strings.Contains(attr, "p") || (len(segs) > 1 && segs[1] == ".pad")
			t.Files = append(t.Files, File{Path: strings.Join(segs, "/"), Size: length, Offset: offset, Padding: pad})
			offset += length
		}
	} else {
		length, _ := info["length"].(int64)
		t.Files = []File{{Path: t.Name, Size: length}}
		offset = length
	}
	expected := (offset + t.PieceLength - 1) / t.PieceLength
	if int64(len(t.Pieces)) != expected {
		return nil, fmt.Errorf("nombre de pièces incohérent (%d au lieu de %d)", len(t.Pieces), expected)
	}
	return t, nil
}

// FileSizes maps every non-padding file path to its size.
func (t *Torrent) FileSizes() map[string]int64 {
	out := make(map[string]int64, len(t.Files))
	for _, f := range t.Files {
		if !f.Padding {
			out[f.Path] = f.Size
		}
	}
	return out
}

func (t *Torrent) TotalSize() int64 {
	var n int64
	for _, f := range t.Files {
		if !f.Padding {
			n += f.Size
		}
	}
	return n
}

// TrackerHosts lists the announce hosts, the stable identity of a tracker.
func (t *Torrent) TrackerHosts() []string {
	var hosts []string
	for _, a := range t.Announce {
		if u, err := url.Parse(a); err == nil && u.Hostname() != "" && !contains(hosts, u.Hostname()) {
			hosts = append(hosts, strings.ToLower(u.Hostname()))
		}
	}
	return hosts
}

// PiecesWithin returns the pieces lying entirely inside the given files (and
// padding), i.e. pieces that can be verified without any other file.
func (t *Torrent) PiecesWithin(present map[string]bool) []int {
	total := int64(0)
	if n := len(t.Files); n > 0 {
		total = t.Files[n-1].Offset + t.Files[n-1].Size
	}
	// mark byte ranges that are NOT available
	type span struct{ a, b int64 }
	var missing []span
	for _, f := range t.Files {
		if f.Size > 0 && !f.Padding && !present[f.Path] {
			missing = append(missing, span{f.Offset, f.Offset + f.Size})
		}
	}
	var out []int
	j := 0
	for i := range t.Pieces {
		a := int64(i) * t.PieceLength
		b := min(a+t.PieceLength, total)
		for j < len(missing) && missing[j].b <= a {
			j++
		}
		if j < len(missing) && missing[j].a < b {
			continue
		}
		out = append(out, i)
	}
	return out
}

// Resolver gives the local path holding a torrent file's data ("" when absent).
type Resolver func(torrentPath string) string

// VerifyPieces hashes the given pieces from local data. It stops at the first
// mismatch and returns its index (-1 when every piece matched).
func (t *Torrent) VerifyPieces(pieces []int, resolve Resolver, stop <-chan struct{}) (bad int, err error) {
	sort.Ints(pieces)
	buf := make([]byte, t.PieceLength)
	open := map[string]*os.File{}
	defer func() {
		for _, f := range open {
			f.Close()
		}
	}()
	total := int64(0)
	if n := len(t.Files); n > 0 {
		total = t.Files[n-1].Offset + t.Files[n-1].Size
	}
	for _, p := range pieces {
		select {
		case <-stop:
			return -1, errors.New("annulé")
		default:
		}
		a := int64(p) * t.PieceLength
		b := min(a+t.PieceLength, total)
		data := buf[:b-a]
		for _, f := range t.Files {
			lo, hi := max(a, f.Offset), min(b, f.Offset+f.Size)
			if lo >= hi {
				continue
			}
			dst := data[lo-a : hi-a]
			if f.Padding {
				clear(dst)
				continue
			}
			local := resolve(f.Path)
			if local == "" {
				return p, fmt.Errorf("fichier absent: %s", f.Path)
			}
			fh := open[local]
			if fh == nil {
				if fh, err = os.Open(local); err != nil {
					return p, err
				}
				open[local] = fh
			}
			if _, err := fh.ReadAt(dst, lo-f.Offset); err != nil && !errors.Is(err, io.EOF) {
				return p, err
			}
		}
		if sum := sha1.Sum(data); !bytes.Equal(sum[:], t.Pieces[p][:]) {
			return p, nil
		}
	}
	return -1, nil
}

// SpotPieces picks a few pieces spread over the given set (first, last and some
// in between) for a cheap pre-check before involving the torrent client.
func SpotPieces(within []int, n int) []int {
	if len(within) <= n {
		return within
	}
	out := make([]int, 0, n)
	for i := range n {
		out = append(out, within[i*(len(within)-1)/(n-1)])
	}
	return out
}

func str(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func contains(list []string, s string) bool {
	return slices.Contains(list, s)
}

// sanitize keeps a path segment from escaping its folder.
func sanitize(seg string) string {
	seg = strings.ReplaceAll(seg, "/", "_")
	seg = strings.ReplaceAll(seg, "\\", "_")
	if seg == "." || seg == ".." {
		seg = "_"
	}
	return path.Clean(seg)
}
