// Package library walks Library Folders and lists their Local Items.
package library

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"torrentlinker/internal/release"
)

type Kind string

const (
	Movie  Kind = "movie"
	Series Kind = "series"
	Music  Kind = "music"
	Ebook  Kind = "ebook"
	Game   Kind = "game"
	Model  Kind = "3d-model"
	Other  Kind = "other"
)

var Kinds = []Kind{Movie, Series, Music, Ebook, Game, Model, Other}

// Auto is the depth value meaning "detect items".
const Auto = -1

type Folder struct {
	ID    int64  `json:"id"`
	Path  string `json:"path"`
	Depth int    `json:"depth"`
	Kind  Kind   `json:"kind"`
}

// Item is one Local Item. Files are relative to the item's parent directory
// (the save path a client would use), with forward slashes.
type Item struct {
	Path      string           `json:"path"`
	Files     map[string]int64 `json:"files"`
	Within    string           `json:"within,omitempty"` // the pack an episode belongs to
	Signature string           `json:"-"`
}

func (it Item) Size() int64 {
	var n int64
	for _, s := range it.Files {
		n += s
	}
	return n
}

func (it Item) SavePath() string { return filepath.Dir(it.Path) }

func (it Item) SingleFile() bool {
	return len(it.Files) == 1 && it.Files[filepath.Base(it.Path)] > 0
}

var exts = map[Kind][]string{
	Movie:  {".mkv", ".m4v", ".mp4", ".avi", ".m2ts", ".ts", ".mov", ".webm", ".wmv", ".mpg", ".iso"},
	Series: {".mkv", ".m4v", ".mp4", ".avi", ".m2ts", ".ts", ".mov", ".webm", ".wmv", ".mpg"},
	Music:  {".flac", ".mp3", ".m4a", ".ogg", ".opus", ".wav", ".ape", ".wv", ".aac", ".dsf"},
	Ebook:  {".epub", ".kepub", ".pdf", ".mobi", ".azw", ".azw3", ".cbz", ".cbr", ".djvu", ".fb2", ".cb7"},
	Game:   {".iso", ".nsp", ".xci", ".exe", ".bin", ".cue", ".chd", ".pkg"},
	Model:  {".stl", ".3mf", ".obj", ".step", ".stp", ".blend", ".lys", ".ply", ".ctb", ".gcode"},
}
var archives = map[string]bool{".rar": true, ".zip": true, ".7z": true}
var support = map[string]bool{".nfo": true, ".txt": true, ".jpg": true, ".jpeg": true, ".png": true, ".srt": true, ".sub": true, ".idx": true, ".ass": true, ".sfv": true, ".url": true, ".md": true, ".xml": true, ".log": true, ".m3u": true, ".db": true, ".ini": true}

func isContent(name string, kind Kind) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if archives[ext] {
		return true
	}
	if list, ok := exts[kind]; ok {
		return slices.Contains(list, ext)
	}
	return !support[ext] && ext != ""
}

// Cache lets a scan reuse a folder's file list when its directory mtimes are unchanged.
type Cache interface {
	Lookup(path, signature string) (map[string]int64, bool)
}

type ScanError struct{ Path, Message string }

type Result struct {
	Items  []Item
	Errors []ScanError
}

func (r *Result) fail(p string, err error) {
	r.Errors = append(r.Errors, ScanError{p, err.Error()})
}

// Scan lists the readable items of a folder. Seeded roots (paths where a client
// torrent starts) are recognised as items in Automatic mode.
func Scan(f Folder, cache Cache, seededRoots map[string]bool) *Result {
	r := &Result{}
	type found struct{ path, within string }
	var paths []found
	if f.Depth == Auto {
		d := detector{kind: f.Kind, seeded: seededRoots, res: r}
		d.container(f.Path, 0)
		for _, it := range d.found {
			paths = append(paths, found{it[0], it[1]})
		}
	} else {
		for _, p := range entriesAtDepth(f.Path, f.Depth, r) {
			paths = append(paths, found{p, ""})
		}
	}
	for _, p := range paths {
		it, err := readItem(p.path, cache)
		if err != nil {
			r.fail(p.path, err)
			continue
		}
		it.Within = p.within
		if len(it.Files) > 0 {
			r.Items = append(r.Items, it)
		}
	}
	return r
}

func entriesAtDepth(root string, depth int, r *Result) []string {
	if depth <= 0 {
		return []string{root}
	}
	var out []string
	level := []string{root}
	for remaining := depth; remaining > 0; remaining-- {
		var next []string
		for _, d := range level {
			entries, err := os.ReadDir(d)
			if err != nil {
				r.fail(d, err)
				continue
			}
			for _, e := range entries {
				p := filepath.Join(d, e.Name())
				if hidden(e.Name()) {
					continue
				}
				if remaining == 1 || !isDir(p) {
					out = append(out, p)
				} else {
					next = append(next, p)
				}
			}
		}
		level = next
	}
	return out
}

func hidden(name string) bool {
	return strings.HasPrefix(name, ".") || name == "@eaDir" || name == "#recycle" || name == "$RECYCLE.BIN" || name == "lost+found"
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ReadItem reads one item afresh.
func ReadItem(p string) (Item, error) { return readItem(p, nil) }

func readItem(p string, cache Cache) (Item, error) {
	st, err := os.Stat(p)
	if err != nil {
		return Item{}, err
	}
	base := filepath.Dir(p)
	if !st.IsDir() {
		return Item{Path: p, Files: map[string]int64{filepath.Base(p): st.Size()}, Signature: fmt.Sprintf("f:%d:%d", st.Size(), st.ModTime().UnixNano())}, nil
	}
	sig, err := signature(p)
	if err != nil {
		return Item{}, err
	}
	if cache != nil {
		if files, ok := cache.Lookup(p, sig); ok {
			return Item{Path: p, Files: files, Signature: sig}, nil
		}
	}
	files := map[string]int64{}
	err = filepath.WalkDir(p, func(fp string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if fp != p && hidden(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Stat(fp) // follows symlinks
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			rel, _ := filepath.Rel(base, fp)
			files[filepath.ToSlash(rel)] = info.Size()
		}
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return Item{Path: p, Files: files, Signature: sig}, nil
}

// signature: every directory's mtime. A folder whose directories all keep their
// mtime holds the same entries, so its file list can be reused without stat-ing
// every file.
func signature(p string) (string, error) {
	var b strings.Builder
	err := filepath.WalkDir(p, func(fp string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if fp != p && hidden(d.Name()) {
				return filepath.SkipDir
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s:%d|", fp, info.ModTime().UnixNano())
		}
		return nil
	})
	return b.String(), err
}

// detector finds items in Automatic mode: each directory is either an item or a
// container whose children are examined in turn. Season packs stay items and
// their episodes are items of their own.
type detector struct {
	kind   Kind
	seeded map[string]bool
	res    *Result
	found  [][2]string
}

const maxDepth = 6

func (d *detector) add(p, within string) { d.found = append(d.found, [2]string{p, within}) }

func (d *detector) container(dir string, depth int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		d.res.fail(dir, err)
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		name := e.Name()
		if hidden(name) {
			continue
		}
		p := filepath.Join(dir, name)
		if !isDir(p) {
			if d.seeded[p] || isContent(name, d.kind) {
				d.add(p, "")
			}
			continue
		}
		switch {
		case d.seeded[p]:
			d.add(p, "")
		case hasDisc(p):
			d.add(p, "")
		case release.IsSeason(name):
			d.add(p, "")
			d.episodes(p, p)
		case release.IsEpisode(name, true):
			d.add(p, "")
		case release.Parse(name).Details && d.directContent(p):
			d.add(p, "")
		case depth+1 >= maxDepth:
			d.add(p, "")
		case d.directContent(p) && !d.hasSubdirs(p):
			d.add(p, "")
		default:
			d.container(p, depth+1)
		}
	}
}

func (d *detector) episodes(pack, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if hidden(e.Name()) {
			continue
		}
		if isDir(p) {
			if release.IsEpisode(e.Name(), true) {
				d.add(p, pack)
			} else {
				d.episodes(pack, p)
			}
		} else if release.IsEpisode(e.Name(), false) {
			d.add(p, pack)
		}
	}
}

func (d *detector) directContent(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(fp string, e fs.DirEntry, err error) error {
		if err != nil || found {
			return filepath.SkipAll
		}
		if !e.IsDir() && isContent(e.Name(), d.kind) {
			found = true
		}
		return nil
	})
	return found
}

func (d *detector) hasSubdirs(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !hidden(e.Name()) && isDir(filepath.Join(dir, e.Name())) {
			return true
		}
	}
	return false
}

func hasDisc(dir string) bool {
	for _, n := range []string{"BDMV", "VIDEO_TS", "AUDIO_TS"} {
		if isDir(filepath.Join(dir, n)) {
			return true
		}
	}
	return false
}
