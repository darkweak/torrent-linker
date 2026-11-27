// Package release reads what a release name says about itself: title, year,
// season, episode and external ids. It is a light, dependency-free stand-in
// for guessit, tuned for search queries rather than full parsing.
package release

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Info struct {
	Title   string
	Year    int
	Season  int  // 0 when unknown
	Episode int  // 0 when unknown
	Pack    bool // a season or multi-season pack
	Details bool // carries release details (resolution, codec, source, group…)
}

var (
	reBrackets = regexp.MustCompile(`\[[^\]]*\]|\{[^}]*\}`)
	reSxxEyy   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[ ._-]?e[p]?[ ._-]?(\d{1,3})(?:[^0-9]|$)`)
	reNxNN     = regexp.MustCompile(`(?:^|[^0-9])(\d{1,2})x(\d{2,3})(?:[^0-9]|$)`)
	reSeason   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:s(\d{1,2})(?:[^0-9e]|$)|(?:saison|season)[ ._-]?(\d{1,2}))`)
	reInteg    = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:int[ée]grale|complete|compl[eè]te)(?:[^a-z]|$)`)
	reDetail   = regexp.MustCompile(`(?i)(?:^|[ ._\-\[(])(2160p|1080p|1080i|720p|576p|480p|4k|uhd|x264|x265|h\.?264|h\.?265|hevc|avc|av1|xvid|divx|bluray|blu-ray|bdrip|brrip|web-?dl|webrip|web|hdtv|dvdrip|remux|hdr|hdr10|dv|truefrench|french|multi|vff|vfq|vostfr|vf2|subfrench|aac|ac3|eac3|dts|ddp?5\.1|atmos|flac|mp3|320|proper|repack|extended|uncut|epub|pdf)(?:[ ._\-\])]|$)`)
	reSpaces   = regexp.MustCompile(`[._\s]+`)
	reIMDb     = regexp.MustCompile(`\b(tt\d{7,9})\b`)
	reTMDb     = regexp.MustCompile(`(?i)tmdb(?:id)?[-=: ]?(\d+)`)
)

var videoExt = map[string]bool{".mkv": true, ".m4v": true, ".mp4": true, ".avi": true, ".m2ts": true, ".ts": true, ".mov": true, ".webm": true, ".wmv": true, ".mpg": true}

// StripExt removes a known media/file extension.
func StripExt(name string) string {
	ext := filepath.Ext(name)
	if ext != "" && len(ext) <= 6 && !strings.ContainsAny(ext[1:], " -") {
		if _, err := strconv.Atoi(ext[1:]); err != nil { // "Movie.2019" is not an extension
			return strings.TrimSuffix(name, ext)
		}
	}
	return name
}

// Parse reads a release or file name.
func Parse(name string) Info {
	var in Info
	clean := reBrackets.ReplaceAllString(name, " ")
	cut := len(clean)
	if m := reSxxEyy.FindStringSubmatchIndex(clean); m != nil {
		in.Season, _ = strconv.Atoi(clean[m[2]:m[3]])
		in.Episode, _ = strconv.Atoi(clean[m[4]:m[5]])
		cut = min(cut, m[0])
	} else if m := reNxNN.FindStringSubmatchIndex(clean); m != nil {
		in.Season, _ = strconv.Atoi(clean[m[2]:m[3]])
		in.Episode, _ = strconv.Atoi(clean[m[4]:m[5]])
		cut = min(cut, m[0])
	} else if m := reSeason.FindStringSubmatchIndex(clean); m != nil {
		g := 2
		if m[2] < 0 {
			g = 4
		}
		in.Season, _ = strconv.Atoi(clean[m[g]:m[g+1]])
		in.Pack = true
		cut = min(cut, m[0])
	}
	if m := reInteg.FindStringIndex(clean); m != nil {
		in.Pack = true
		in.Season = 0
		cut = min(cut, m[0])
	}
	detail := len(clean)
	if m := reDetail.FindStringIndex(clean); m != nil {
		detail = m[0]
	}
	// the last year before the release details, unless it starts the name
	yearPos := -1
	for _, pos := range years(clean) {
		if pos > 0 && pos <= detail && pos <= cut {
			yearPos = pos
		}
	}
	if yearPos > 0 {
		in.Year, _ = strconv.Atoi(clean[yearPos : yearPos+4])
		cut = yearPos
	}
	if m := reDetail.FindStringIndex(clean); m != nil {
		in.Details = true
		cut = min(cut, m[0])
	}
	title := clean[:cut]
	title = strings.NewReplacer("(", " ", ")", " ", "-", " ").Replace(title)
	in.Title = strings.TrimSpace(reSpaces.ReplaceAllString(title, " "))
	if in.Title == "" {
		in.Title = strings.TrimSpace(reSpaces.ReplaceAllString(clean, " "))
	}
	if in.Year > 0 || in.Season > 0 {
		in.Details = true
	}
	return in
}

// IsEpisode: an explicit episode marker on a video file or a folder.
func IsEpisode(name string, isDir bool) bool {
	if !isDir && !videoExt[strings.ToLower(filepath.Ext(name))] {
		return false
	}
	return reSxxEyy.MatchString(name) || reNxNN.MatchString(name)
}

// IsSeason: a season or show pack name.
func IsSeason(name string) bool {
	in := Parse(name)
	return in.Pack && in.Episode == 0
}

func IsVideo(name string) bool { return videoExt[strings.ToLower(filepath.Ext(name))] }

// IDs finds IMDb/TMDb ids in a name or in small .nfo files of the item.
type IDs struct{ IMDb, TMDb string }

func FindIDs(name string, nfoPaths []string) IDs {
	texts := []string{name}
	for _, p := range nfoPaths {
		if st, err := os.Stat(p); err == nil && st.Size() <= 256*1024 {
			if b, err := os.ReadFile(p); err == nil {
				texts = append(texts, string(b))
			}
		}
	}
	var ids IDs
	for _, t := range texts {
		if ids.IMDb == "" {
			if m := reIMDb.FindStringSubmatch(t); m != nil {
				ids.IMDb = m[1]
			}
		}
		if ids.TMDb == "" {
			if m := reTMDb.FindStringSubmatch(t); m != nil {
				ids.TMDb = m[1]
			}
		}
	}
	return ids
}

// NameQuery is the plain-text search for any kind: the name without brackets,
// extension or separators.
func NameQuery(name string, singleFile bool) string {
	if singleFile {
		name = StripExt(name)
	}
	name = reBrackets.ReplaceAllString(name, " ")
	name = strings.NewReplacer("(", " ", ")", " ").Replace(name)
	name = regexp.MustCompile(`[._\-\s]+`).ReplaceAllString(name, " ")
	return strings.TrimSpace(name)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// years lists the positions of standalone 19xx/20xx numbers.
func years(s string) []int {
	var out []int
	for i := 0; i+4 <= len(s); i++ {
		if (s[i] == '1' && s[i+1] == '9' || s[i] == '2' && s[i+1] == '0') && isDigit(s[i+2]) && isDigit(s[i+3]) &&
			(i == 0 || !isDigit(s[i-1])) && (i+4 == len(s) || !isDigit(s[i+4])) {
			out = append(out, i)
		}
	}
	return out
}
