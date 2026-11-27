// Package upload turns a Local Item that no torrent matches into a new C411
// upload: a release name following the tracker's rules, the file layout of the
// torrent, an NFO, a BBCode description, the checkable rules (refusals) and
// the ones only the uploader can judge (warnings).
package upload

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"torrentlinker/internal/mediainfo"
)

const NOTAG = "NOTAG"
const imagePlaceholder = "…"

type Sub struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type Category struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
	Root  int    `json:"root"` // Torznab category to look for existing releases
	Subs  []Sub  `json:"subs"`
}

// Categories are C411's (GET /api/categories); Nulled and Adult get no profile.
var Categories = []Category{
	{1, "Films & Vidéos", 2000, []Sub{{6, "Film"}, {7, "Série TV"}, {1, "Animation"}, {2, "Série d'animation"}, {4, "Documentaire"},
		{57, "Série documentaire"}, {5, "Émission TV"}, {3, "Concert"}, {8, "Spectacle"}, {9, "Sport"}, {10, "Clips musicaux"}, {54, "Collection"}}},
	{2, "Ebook", 7000, []Sub{{14, "Livres"}, {11, "Livres audio"}, {12, "BD"}, {13, "Comics"}, {15, "Mangas"}, {16, "Presse"},
		{59, "Partitions & tablatures"}, {60, "Revues & manuels techniques"}}},
	{3, "Audio", 3000, []Sub{{18, "Musique"}, {19, "Podcast"}, {20, "Samples"}, {17, "Karaoké"}}},
	{4, "Applications", 4000, []Sub{{27, "Windows"}, {24, "macOS"}, {23, "Linux"}, {25, "Smartphone"}, {26, "Tablette"}, {22, "Formation"}, {21, "Autre"}}},
	{5, "Jeux Vidéo", 1000, []Sub{{36, "Windows"}, {30, "macOS"}, {29, "Linux"}, {32, "Nintendo"}, {34, "Sony"}, {31, "Microsoft"},
		{33, "Smartphone"}, {35, "Tablette"}, {55, "VR"}, {28, "Autre"}}},
	{6, "Emulation", 1000, []Sub{{38, "ROMs"}, {37, "Émulateurs"}}},
	{7, "GPS", 4050, []Sub{{40, "Cartes"}, {39, "Applications"}, {41, "Divers"}}},
	{10, "Imprimante 3D", 8010, []Sub{{51, "Objets"}, {52, "Personnages"}, {53, "Pack"}}},
}

func CategoryByID(id int) (Category, bool) {
	for _, c := range Categories {
		if c.ID == id {
			return c, true
		}
	}
	return Category{}, false
}

func (c Category) HasSub(id int) bool {
	for _, s := range c.Subs {
		if s.ID == id {
			return true
		}
	}
	return false
}

// DefaultCategory is the category a library kind proposes (0: the user picks).
func DefaultCategory(kind string) int {
	return map[string]int{"movie": 1, "series": 1, "ebook": 2, "music": 3, "game": 5, "3d-model": 10}[kind]
}

// File is one file of the upload: its path in the torrent (release name first)
// and its path in the Local Item (relative to the item's parent folder).
type File struct {
	TorrentPath string `json:"torrent_path"`
	LocalPath   string `json:"local_path"`
	Size        int64  `json:"size"`
}

// Issue is a refusal (blocks sending) or a warning (to judge).
type Issue struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// TMDb is what TMDb says of a film or series (in French).
type TMDb struct {
	ID            int            `json:"id"`
	Type          string         `json:"type"` // movie | tv
	Title         string         `json:"title"`
	OriginalTitle string         `json:"original_title"`
	Year          string         `json:"year"`
	Overview      string         `json:"overview"`
	Poster        string         `json:"poster"`
	Raw           map[string]any `json:"-"`
}

// Ctx is what a profile works from.
type Ctx struct {
	Name      string           // the item's own name: a file's stem or a folder's name
	Full      string           // the item's file or folder name
	IsFile    bool             // the item is a single file
	Files     map[string]int64 // content files (ignored ones left out), relative to the save folder
	Save      string           // the item's parent folder
	Team      string           // the team tag chosen by the user ("" → from the name, else NOTAG)
	Facts     map[string]*mediainfo.Facts
	MediaInfo bool // MediaInfo is installed
	TMDb      *TMDb
}

func (c *Ctx) paths() []string {
	out := make([]string, 0, len(c.Files))
	for p := range c.Files {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (c *Ctx) total() int64 {
	var n int64
	for _, s := range c.Files {
		n += s
	}
	return n
}

// Profile is what one C411 category needs to become an upload.
type Profile interface {
	Category() int
	DefaultSub(c *Ctx) int
	// Inspect lists the files MediaInfo should read.
	Inspect(c *Ctx) []string
	Name(c *Ctx, sub int) string
	MediaExts() []string // a lone file of these in a folder is named the release
	Refusals(c *Ctx, sub int) []Issue
	Warnings(c *Ctx, sub int) []Issue
	NFO(c *Ctx, title string, files []File) string
	Description(c *Ctx, title string, files []File, sub int) string
	// Hints are tokens to pre-select C411's category options, by option-name prefix.
	Hints(c *Ctx, sub int) map[string][]string
	Extra(c *Ctx, files []File) map[string]any
}

func ProfileFor(category int) Profile {
	switch category {
	case 1:
		return videoProfile{}
	case 2:
		return ebookProfile{}
	case 3:
		return audioProfile{}
	case 4:
		return appsProfile{}
	case 5:
		return gamesProfile{}
	case 6:
		return emulationProfile{}
	case 7:
		return gpsProfile{}
	case 10:
		return modelProfile{}
	}
	return nil
}

// ---- naming helpers ----

func ascii(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		if r < 128 && !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var nonWord = regexp.MustCompile(`[^A-Za-z0-9]+`)

// words: "Petit étau de bureau" → "Petit.Etau.De.Bureau".
func words(s string) string {
	var out []string
	for _, w := range nonWord.Split(ascii(s), -1) {
		if w != "" {
			out = append(out, strings.ToUpper(w[:1])+w[1:])
		}
	}
	return strings.Join(out, ".")
}

var segmentBad = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
var dots = regexp.MustCompile(`\.{2,}`)

// cleanSegment: a file or folder name without accents or spaces.
func cleanSegment(name string) string {
	s := strings.Trim(dots.ReplaceAllString(segmentBad.ReplaceAllString(ascii(name), "."), "."), ".")
	if s == "" {
		return "_"
	}
	return s
}

// teamTag keeps letters and digits only ("Tsundere-Raws" → "TsundereRaws").
func teamTag(s string) string { return nonWord.ReplaceAllString(ascii(s), "") }

var trailingTeam = regexp.MustCompile(`-([A-Za-z0-9]+(?:-[A-Za-z0-9]+)?)$`)

// nameTeam is the team tag a release name ends with.
func nameTeam(stem string) string {
	if m := trailingTeam.FindStringSubmatch(stem); m != nil {
		t := teamTag(m[1])
		switch strings.ToUpper(t) {
		case "DL", "WEBDL", "RIP", "MA", "HD", "LC":
			return ""
		}
		return t
	}
	return ""
}

func ext(p string) string {
	e := path.Ext(p)
	if e == "" {
		return ""
	}
	return strings.ToLower(e[1:])
}

func stem(p string) string {
	b := path.Base(p)
	if e := path.Ext(b); e != "" && len(e) <= 6 {
		return strings.TrimSuffix(b, e)
	}
	return b
}

func in(s string, list ...string) bool {
	return slices.Contains(list, s)
}

// HumanSize writes sizes as C411's French NFOs do.
func HumanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d o", n)
	}
	f := float64(n)
	for _, u := range []string{"Ko", "Mo", "Go"} {
		f /= 1024
		if f < 1024 {
			return fmt.Sprintf("%.1f %s", f, u)
		}
	}
	return fmt.Sprintf("%.1f To", f/1024)
}

func clock(sec float64) string {
	t := int(sec + 0.5)
	h, m, s := t/3600, t%3600/60, t%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// Files lays the content out under the release name: a single file becomes
// "<title>.<ext>"; a folder becomes "<title>/…" with clean names below, and a
// folder holding a single media file names it after the release too (C411's
// detag engine compares media file names with the title).
func Files(c *Ctx, title string, media []string) ([]File, error) {
	if c.IsFile {
		for p, s := range c.Files {
			return []File{{TorrentPath: title + "." + ext(p), LocalPath: p, Size: s}}, nil
		}
		return nil, fmt.Errorf("aucun fichier")
	}
	var medias []string
	for p := range c.Files {
		if in(ext(p), media...) {
			medias = append(medias, p)
		}
	}
	seen := map[string]bool{}
	var out []File
	for _, p := range c.paths() {
		parts := strings.Split(p, "/")[1:]
		for i, s := range parts {
			parts[i] = cleanSegment(s)
		}
		tp := strings.Join(append([]string{title}, parts...), "/")
		if len(medias) == 1 && p == medias[0] {
			tp = title + "/" + title + "." + ext(p)
		}
		key := strings.ToLower(tp)
		if seen[key] {
			return nil, fmt.Errorf("deux fichiers porteraient le même nom: %s", tp)
		}
		seen[key] = true
		out = append(out, File{TorrentPath: tp, LocalPath: p, Size: c.Files[p]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TorrentPath < out[j].TorrentPath })
	return out, nil
}

func inner(f File) string {
	_, rest, ok := strings.Cut(f.TorrentPath, "/")
	if !ok {
		return f.TorrentPath
	}
	return rest
}

// fileList is the "Contenu :" block of the simple NFOs.
func fileList(files []File) []string {
	width := 0
	for _, f := range files {
		width = max(width, len([]rune(inner(f))))
	}
	lines := []string{"Contenu :"}
	for _, f := range files {
		n := inner(f)
		lines = append(lines, fmt.Sprintf("  %s%s  %10s", n, strings.Repeat(" ", width-len([]rune(n))), HumanSize(f.Size)))
	}
	return lines
}

func nfoRows(title string, rows [][2]string, files []File) string {
	lines := []string{title, ""}
	for _, r := range rows {
		v := r[1]
		if v == "" {
			v = "-"
		}
		lines = append(lines, fmt.Sprintf("%s : %s", (r[0] + " " + strings.Repeat(".", 16))[:16], v))
	}
	lines = append(lines, "")
	lines = append(lines, fileList(files)...)
	return strings.Join(lines, "\n") + "\n"
}

func spoilerList(files []File) []string {
	if len(files) < 2 {
		return nil
	}
	out := []string{"", "[spoiler=Contenu][list]"}
	for _, f := range files {
		out = append(out, "[*]"+inner(f))
	}
	return append(out, "[/list][/spoiler]")
}

func image(url string) string {
	if url == "" {
		url = imagePlaceholder
	}
	return "[center][img]" + url + "[/img][/center]"
}

func archives(c *Ctx) []string {
	found := map[string]bool{}
	for p := range c.Files {
		if in(ext(p), "rar", "zip", "7z") {
			found[ext(p)] = true
		}
	}
	return keys(found)
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func noFile(c *Ctx) []Issue {
	if len(c.Files) == 0 {
		return []Issue{{"no-file", "Aucun fichier à envoyer (tous les fichiers sont ignorés)."}}
	}
	return nil
}

func archiveIssue(c *Ctx) []Issue {
	if a := archives(c); len(a) > 0 {
		return []Issue{{"archive", "Archives interdites dans cette catégorie : " + strings.Join(a, ", ") + " (extrayez-les avant)."}}
	}
	return nil
}
