package upload

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"unicode"

	"torrentlinker/internal/match"
	"torrentlinker/internal/mediainfo"
	"torrentlinker/internal/release"
)

// Input describes what to prepare.
type Input struct {
	ItemPath string
	Files    map[string]int64 // relative to the item's parent folder
	Category int
	Sub      int    // 0: the profile's default
	Team     string // team tag / source
	Title    string // a name chosen by the user ("" → suggested)
	Ignore   match.IgnoreList
	TMDb     *TMDbClient
	// Facts already read (by local path and size) are reused; MediaInfo is slow on big folders.
	Facts map[string]*mediainfo.Facts
}

// Prepared is an upload ready for review.
type Prepared struct {
	Category    int                         `json:"category"`
	Sub         int                         `json:"sub"`
	Name        string                      `json:"name"`
	Suggested   string                      `json:"suggested"`
	Files       []File                      `json:"files"`
	NFO         string                      `json:"nfo"`
	Description string                      `json:"description"`
	Refusals    []Issue                     `json:"refusals"`
	Warnings    []Issue                     `json:"warnings"`
	Hints       map[string][]string         `json:"hints"`
	Extra       map[string]any              `json:"-"`
	Query       string                      `json:"query"` // title words to look for existing releases
	TMDb        *TMDb                       `json:"tmdb,omitempty"`
	Facts       map[string]*mediainfo.Facts `json:"-"`
	Size        int64                       `json:"size"`
}

const maxInspect = 200

func Prepare(ctx context.Context, in Input) (*Prepared, error) {
	cat, ok := CategoryByID(in.Category)
	if !ok {
		return nil, fmt.Errorf("catégorie C411 inconnue: %d", in.Category)
	}
	prof := ProfileFor(in.Category)
	if prof == nil {
		return nil, fmt.Errorf("pas de profil pour la catégorie %s", cat.Label)
	}
	content := map[string]int64{}
	for p, s := range in.Files {
		if !in.Ignore.Matches(p) {
			content[p] = s
		}
	}
	full := filepath.Base(in.ItemPath)
	_, single := in.Files[full]
	c := &Ctx{Full: full, Name: full, IsFile: single && len(in.Files) == 1, Files: content, Save: filepath.Dir(in.ItemPath),
		Team: in.Team, Facts: map[string]*mediainfo.Facts{}, MediaInfo: mediainfo.Available()}
	if c.IsFile {
		c.Name = release.StripExt(full)
	}
	// MediaInfo on the files the profile needs
	for i, p := range prof.Inspect(c) {
		if i >= maxInspect || ctx.Err() != nil {
			break
		}
		if f, ok := in.Facts[p]; ok && f != nil {
			c.Facts[p] = f
			continue
		}
		if !c.MediaInfo {
			break
		}
		if f, err := mediainfo.Read(ctx, filepath.Join(c.Save, filepath.FromSlash(p))); err == nil {
			c.Facts[p] = f
		}
	}
	if in.Category == 1 && in.TMDb != nil {
		c.TMDb = in.TMDb.Identify(ctx, c.Name, filesText(c))
	}
	sub := in.Sub
	if sub == 0 || !cat.HasSub(sub) {
		sub = prof.DefaultSub(c)
	}
	suggested := prof.Name(c, sub)
	name := strings.TrimSpace(in.Title)
	if name == "" {
		name = suggested
	}
	if err := validName(name); err != nil {
		return nil, err
	}
	files, err := Files(c, name, prof.MediaExts())
	if err != nil {
		return nil, err
	}
	p := &Prepared{Category: in.Category, Sub: sub, Name: name, Suggested: suggested, Files: files, TMDb: c.TMDb, Facts: c.Facts,
		NFO: prof.NFO(c, name, files), Description: prof.Description(c, name, files, sub),
		Refusals: prof.Refusals(c, sub), Warnings: prof.Warnings(c, sub), Hints: prof.Hints(c, sub), Extra: prof.Extra(c, files),
		Query: release.NameQuery(full, c.IsFile)}
	if in.Category == 1 {
		if info := release.Parse(c.Name); info.Title != "" {
			p.Query = info.Title
		}
	}
	for _, f := range files {
		p.Size += f.Size
	}
	if p.Refusals == nil {
		p.Refusals = []Issue{}
	}
	if p.Warnings == nil {
		p.Warnings = []Issue{}
	}
	return p, nil
}

func filesText(c *Ctx) []string {
	var nfos []string
	for p := range c.Files {
		if ext(p) == "nfo" {
			nfos = append(nfos, filepath.Join(c.Save, filepath.FromSlash(p)))
		}
	}
	return nfos
}

func validName(name string) error {
	if name == "" || len(name) > 250 {
		return fmt.Errorf("nom de release vide ou trop long")
	}
	for _, r := range name {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return fmt.Errorf("caractère interdit dans le nom de release: %q", r)
		}
	}
	return nil
}

// ---- category options ----

type OptionValue struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type OptionType struct {
	ID       int           `json:"id"`
	Name     string        `json:"name"`
	Multiple bool          `json:"multiple"`
	Required bool          `json:"required"`
	Values   []OptionValue `json:"values"`
}

func normLabel(s string) string {
	return strings.ToLower(nonWord.ReplaceAllString(ascii(s), ""))
}

// SuggestOptions picks values whose label names a hint token.
func SuggestOptions(types []OptionType, hints map[string][]string) map[int][]int {
	out := map[int][]int{}
	for _, t := range types {
		name := strings.ToLower(t.Name)
		var tokens []string
		for prefix, ts := range hints {
			if strings.HasPrefix(name, prefix) || strings.HasPrefix(ascii(name), ascii(prefix)) {
				tokens = ts
			}
		}
		for _, tok := range tokens {
			n := normLabel(tok)
			if n == "" {
				continue
			}
			var ids []int
			for _, v := range t.Values {
				if l := normLabel(v.Label); l == n || strings.Contains(l, n) {
					ids = append(ids, v.ID)
				}
			}
			if len(ids) > 0 {
				if !t.Multiple {
					ids = ids[:1]
				}
				out[t.ID] = ids
				break
			}
		}
	}
	return out
}

// MissingOptions lists the required options left empty.
func MissingOptions(types []OptionType, chosen map[int][]int) []Issue {
	var out []Issue
	for _, t := range types {
		if t.Required && len(chosen[t.ID]) == 0 {
			out = append(out, Issue{"option-missing", "Option obligatoire non renseignée : " + t.Name + "."})
		}
	}
	return out
}

// OptionsBody is the draft's "options": a list for a multiple choice, the id otherwise.
func OptionsBody(types []OptionType, chosen map[int][]int) map[string]any {
	body := map[string]any{}
	for _, t := range types {
		v := chosen[t.ID]
		if len(v) == 0 {
			continue
		}
		if t.Multiple {
			body[fmt.Sprint(t.ID)] = v
		} else {
			body[fmt.Sprint(t.ID)] = v[0]
		}
	}
	return body
}

// DraftBody is the JSON C411's upload page sends to save a draft.
func DraftBody(name, description string, category, sub int, torrent []byte, nfo string, options map[string]any, extra map[string]any) map[string]any {
	if options == nil {
		options = map[string]any{}
	}
	body := map[string]any{
		"name": name, "title": name, "description": description, "categoryId": category, "subcategoryId": sub,
		"options": options, "tmdbData": nil, "musicData": nil, "rawgData": nil, "bookData": nil, "mediainfo": nil,
		"identifiers": []any{}, "templateId": nil, "uploaderNote": nil, "ebookMetadata": nil,
		"torrentFileName": name + ".torrent", "torrentFileData": base64.StdEncoding.EncodeToString(torrent),
		"nfoFileName": name + ".nfo", "nfoFileData": base64.StdEncoding.EncodeToString([]byte(nfo)),
	}
	maps.Copy(body, extra)
	return body
}

// Pairs maps torrent paths to local paths (a full match by construction).
func Pairs(files []File) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		out[f.TorrentPath] = f.LocalPath
	}
	return out
}
