package upload

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// ---- Ebook ----

var (
	ebookFormats = []string{"epub", "pdf", "mobi", "djvu", "cbz", "cbr", "jpg", "png", "mp3", "m4b", "m4a", "flac"}
	dateRe       = regexp.MustCompile(`\b((?:19|20)\d\d)(?:[-._ ](0[1-9]|1[0-2]))?(?:[-._ ](0[1-9]|[12]\d|3[01]))?\b`)
	volumeRe     = regexp.MustCompile(`(?i)(?:\b|_)(?:t|tome|vol|volume)[ ._-]*0*(\d{1,3})\b`)
	bracketsRe   = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|\{[^}]*\}`)
)

const (
	subAudiobook = 11
	subBD        = 12
	subComics    = 13
	subBooks     = 14
	subManga     = 15
	subPress     = 16
)

type ebookProfile struct{}

func (ebookProfile) Category() int       { return 2 }
func (ebookProfile) MediaExts() []string { return nil }

func formatsEbook(c *Ctx) []string {
	present := map[string]bool{}
	for p := range c.Files {
		e := ext(p)
		if e == "jpeg" {
			e = "jpg"
		}
		present[e] = true
	}
	var out []string
	for _, f := range ebookFormats {
		if present[f] {
			out = append(out, f)
		}
	}
	return out
}

func anyIn(list []string, set ...string) bool {
	for _, x := range list {
		if in(x, set...) {
			return true
		}
	}
	return false
}

func (ebookProfile) Inspect(c *Ctx) []string {
	var out []string
	for _, p := range c.paths() {
		if in(ext(p), "mp3", "m4a", "m4b", "flac") {
			out = append(out, p)
		}
	}
	return out
}

func (ebookProfile) DefaultSub(c *Ctx) int {
	f := formatsEbook(c)
	docs := anyIn(f, "epub", "pdf", "mobi", "djvu")
	switch {
	case anyIn(f, "cbz", "cbr") || (anyIn(f, "jpg", "png") && !docs):
		return subBD
	case anyIn(f, "mp3", "m4b", "m4a", "flac"):
		return subAudiobook
	}
	return subBooks
}

// guessBook: (title, author, date) from "Auteur - Titre".
func guessBook(name string, press bool) (string, string, string) {
	if in(ext(name), ebookFormats...) {
		name = stem(name)
	}
	name = bracketsRe.ReplaceAllString(name, " ")
	date := ""
	if press {
		if m := dateRe.FindStringSubmatch(name); m != nil {
			var parts []string
			for _, g := range m[1:] {
				if g != "" {
					parts = append(parts, g)
				}
			}
			date = strings.Join(parts, ".")
			name = strings.Replace(name, m[0], " ", 1)
		}
	}
	name = volumeRe.ReplaceAllString(name, " ")
	var parts []string
	for _, p := range regexp.MustCompile(`\s+-\s+`).Split(strings.TrimSpace(name), -1) {
		if p = strings.Trim(p, " ._-"); p != "" {
			parts = append(parts, p)
		}
	}
	if press || len(parts) < 2 {
		return strings.Join(parts, " "), "", date
	}
	return strings.Join(parts[1:], " "), parts[0], date
}

func volumeRange(c *Ctx) string {
	nums := map[int]bool{}
	for p := range c.Files {
		if m := volumeRe.FindStringSubmatch(stem(p)); m != nil {
			var n int
			fmt.Sscan(m[1], &n)
			nums[n] = true
		}
	}
	if len(nums) < 2 {
		return ""
	}
	var list []int
	for n := range nums {
		list = append(list, n)
	}
	sort.Ints(list)
	return fmt.Sprintf("[T%02d.a.T%02d]", list[0], list[len(list)-1])
}

func (ebookProfile) Name(c *Ctx, sub int) string {
	press := sub == subPress
	title, author, date := guessBook(c.Full, press)
	parts := []string{words(title)}
	if !c.IsFile {
		parts = append(parts, volumeRange(c))
	}
	if press {
		parts = append(parts, words(date))
	} else {
		parts = append(parts, words(author))
	}
	var fs []string
	for _, f := range formatsEbook(c) {
		fs = append(fs, strings.ToUpper(f))
	}
	parts = append(parts, "FRENCH", strings.Join(fs, "-"))
	team := teamTag(c.Team)
	if team == "" {
		team = NOTAG
	}
	return joinParts(parts) + "-" + team
}

func (ebookProfile) Refusals(c *Ctx, sub int) []Issue {
	if r := noFile(c); r != nil {
		return r
	}
	out := archiveIssue(c)
	if len(formatsEbook(c)) == 0 {
		out = append(out, Issue{"no-ebook-format", "Aucun format accepté (EPUB, PDF, MOBI, DjVu, CBZ, CBR, JPG/PNG, MP3/M4B/M4A/FLAC pour les livres audio)."})
	}
	low := map[string]bool{}
	for _, f := range c.Facts {
		if f != nil && f.Music != nil && !f.Music.Lossless && f.Music.Constant && f.Music.Bitrate > 0 && f.Music.Bitrate < 64 {
			low[fmt.Sprintf("%s %d kbps", f.Music.Codec, f.Music.Bitrate)] = true
		}
	}
	if len(low) > 0 {
		out = append(out, Issue{"low-bitrate", "Débit trop bas pour un livre audio : " + strings.Join(keys(low), ", ") + " (minimum 64)."})
	}
	return out
}

func (ebookProfile) Warnings(c *Ctx, sub int) []Issue {
	out := []Issue{
		{"french-only", "Ebooks : contenu en français uniquement."},
		{"no-duplicate", "Doublons strictement interdits (un autre format n'en est pas un)."},
	}
	if len(formatsEbook(c)) > 2 {
		out = append(out, Issue{"few-formats", "Au plus deux ou trois formats d'un même livre."})
	}
	if len(c.Files) > 1 && !c.IsFile && (sub == subBD || sub == subComics || sub == subManga) {
		out = append(out, Issue{"whole-volumes", "Volumes complets uniquement."})
		if sub == subBD {
			out = append(out, Issue{"every-volume", "Un pack de BD contient tous les volumes de la série."})
		}
	}
	return out
}

func (ebookProfile) NFO(c *Ctx, title string, files []File) string {
	book, author, _ := guessBook(c.Full, false)
	var fs []string
	for _, f := range formatsEbook(c) {
		fs = append(fs, strings.ToUpper(f))
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return nfoRows(title, [][2]string{{"Titre", book}, {"Auteur", author}, {"Format", strings.Join(fs, ", ")}, {"Langue", "Français"},
		{"Fichiers", fmt.Sprint(len(files))}, {"Taille totale", HumanSize(total)}}, files)
}

func (ebookProfile) Description(c *Ctx, title string, files []File, sub int) string {
	book, author, _ := guessBook(c.Full, false)
	var fs []string
	for _, f := range formatsEbook(c) {
		fs = append(fs, strings.ToUpper(f))
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	lines := []string{image(""), "", "[center][h2]" + book + "[/h2][/center]", "", "[h3]Présentation[/h3]", "", "", "[h3]Informations[/h3]", "[b]Titre :[/b] " + book}
	if author != "" {
		lines = append(lines, "[b]Auteur :[/b] "+author)
	}
	lines = append(lines, "[b]Format :[/b] "+strings.Join(fs, ", "), "[b]Langue :[/b] Français",
		fmt.Sprintf("[b]Fichiers :[/b] %d", len(files)), "[b]Taille totale :[/b] "+HumanSize(total))
	lines = append(lines, spoilerList(files)...)
	return strings.Join(lines, "\n") + "\n"
}

func (ebookProfile) Hints(c *Ctx, sub int) map[string][]string {
	return map[string][]string{"format": formatsEbook(c), "langue": {"Français"}}
}

func (ebookProfile) Extra(c *Ctx, files []File) map[string]any { return nil }

// ---- 3D models ----

var formats3D = []string{"stl", "3mf", "obj", "step", "stp", "gcode", "blend", "f3d", "f3z", "sldprt", "fcstd"}

const sub3DPack = 53

type modelProfile struct{}

func (modelProfile) Category() int           { return 10 }
func (modelProfile) MediaExts() []string     { return nil }
func (modelProfile) Inspect(c *Ctx) []string { return nil }

func found3D(c *Ctx) []string {
	present := map[string]bool{}
	for p := range c.Files {
		present[ext(p)] = true
	}
	var out []string
	for _, f := range formats3D {
		if present[f] {
			out = append(out, strings.ToUpper(f))
		}
	}
	return out
}

func (modelProfile) DefaultSub(c *Ctx) int {
	n := 0
	for p := range c.Files {
		if in(ext(p), formats3D...) {
			n++
		}
	}
	if n > 1 {
		return sub3DPack
	}
	return 51
}

func (modelProfile) Name(c *Ctx, sub int) string {
	source := words(c.Team)
	if source == "" {
		source = NOTAG
	}
	parts := []string{words(c.Name), source}
	if sub == sub3DPack {
		parts = append(parts, "[PACK]")
	}
	parts = append(parts, strings.Join(found3D(c), "-"))
	return joinParts(parts)
}

func (modelProfile) Refusals(c *Ctx, sub int) []Issue {
	if r := noFile(c); r != nil {
		return r
	}
	out := archiveIssue(c)
	if len(found3D(c)) == 0 {
		out = append(out, Issue{"no-3d-file", "Aucun fichier 3D (STL, 3MF, OBJ, STEP, GCODE, BLEND…)."})
	}
	return out
}

func (modelProfile) Warnings(c *Ctx, sub int) []Issue {
	out := []Issue{{"paid-creators", "Pas de fichiers payants de créateurs indépendants."}}
	if sub == sub3DPack {
		out = append(out, Issue{"pack-theme", "Un pack = un seul thème."})
	}
	return out
}

func (modelProfile) NFO(c *Ctx, title string, files []File) string {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return nfoRows(title, [][2]string{{"Nom", title}, {"Fichiers", fmt.Sprint(len(files))}, {"Taille totale", HumanSize(total)},
		{"Format", strings.Join(found3D(c), ", ")}}, files)
}

func (modelProfile) Description(c *Ctx, title string, files []File, sub int) string {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	source := c.Team
	if source == "" {
		source = "Inconnue"
	}
	lines := []string{image(""), "", "[center][h2]" + title + "[/h2][/center]", "", "[h3]Présentation[/h3]", "", "", "[h3]Informations[/h3]",
		"[b]Source :[/b] " + source, "[b]Formats :[/b] " + strings.Join(found3D(c), ", "), fmt.Sprintf("[b]Fichiers :[/b] %d", len(files)),
		"[b]Taille totale :[/b] " + HumanSize(total)}
	lines = append(lines, spoilerList(files)...)
	return strings.Join(lines, "\n") + "\n"
}

func (modelProfile) Hints(c *Ctx, sub int) map[string][]string { return nil }
func (modelProfile) Extra(c *Ctx, files []File) map[string]any { return nil }
