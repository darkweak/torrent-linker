package upload

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"torrentlinker/internal/mediainfo"
)

// C411's Audio category: albums, podcasts, samples.

var (
	audioAccepted = []string{"flac", "m4a", "wav", "wv", "aif", "aiff", "mp3", "ogg", "wma"}
	audioRefused  = []string{"ape", "opus", "aac", "ac3", "dts", "m4b", "mka", "mpc", "tta", "tak", "mp2", "dsf", "dff"}
	albumYear     = regexp.MustCompile(`[\[(]\s*((?:19|20)\d\d)\s*[\])]|\b((?:19|20)\d\d)\b`)
)

const (
	subMusic   = 18
	subPodcast = 19
	subSamples = 20
)

type audioProfile struct{}

func (audioProfile) Category() int         { return 3 }
func (audioProfile) MediaExts() []string   { return nil }
func (audioProfile) DefaultSub(c *Ctx) int { return subMusic }

func audioFiles(c *Ctx) []string {
	var out []string
	for _, p := range c.paths() {
		if in(ext(p), audioAccepted...) {
			out = append(out, p)
		}
	}
	return out
}

func (audioProfile) Inspect(c *Ctx) []string { return audioFiles(c) }

func tags(c *Ctx) []*mediainfo.Music {
	var out []*mediainfo.Music
	for _, p := range audioFiles(c) {
		if f := c.Facts[p]; f != nil && f.Music != nil {
			out = append(out, f.Music)
		}
	}
	return out
}

// guessAlbum: (artist, album, year) from "Artiste - Album (2001)".
func guessAlbum(name string) (string, string, string) {
	year := ""
	if m := albumYear.FindStringSubmatch(name); m != nil {
		year = m[1] + m[2]
		name = strings.Replace(name, m[0], " ", 1)
	}
	name = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)`).ReplaceAllString(name, " ")
	parts := strings.SplitN(name, " - ", 2)
	if len(parts) == 2 {
		return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), year
	}
	return "", strings.TrimSpace(strings.Trim(name, " ._-")), year
}

func mostCommon(values []string) string {
	count := map[string]int{}
	best := ""
	for _, v := range values {
		if v == "" {
			continue
		}
		count[v]++
		if count[v] > count[best] {
			best = v
		}
	}
	return best
}

// format: FLAC.16bit.44.1kHz (lossless) or MP3.320kbps.
func audioFormat(t []*mediainfo.Music, c *Ctx, samples bool) string {
	if len(t) == 0 {
		for _, p := range audioFiles(c) {
			if samples {
				return ext(p)
			}
			return strings.ToUpper(ext(p))
		}
		return ""
	}
	m := t[0]
	codec := m.Codec
	if samples {
		codec = strings.ToLower(codec)
	}
	if m.Lossless {
		parts := []string{codec}
		if m.Bits > 0 {
			parts = append(parts, fmt.Sprintf("%dbit", m.Bits))
		}
		if m.SampleRate > 0 {
			parts = append(parts, strings.TrimSuffix(fmt.Sprintf("%.1f", float64(m.SampleRate)/1000), ".0")+"kHz")
		}
		if samples && m.SampleRate > 0 && m.Bits > 0 {
			return codec + "." + fmt.Sprint(m.SampleRate*m.Bits*2/1000) + "kbps"
		}
		return strings.Join(parts, ".")
	}
	if !m.Constant {
		return codec + ".VBR"
	}
	return fmt.Sprintf("%s.%dkbps", codec, m.Bitrate)
}

func cdRip(t []*mediainfo.Music, c *Ctx) bool {
	if len(t) == 0 {
		return false
	}
	for _, m := range t {
		if !m.Lossless || m.Bits != 16 || m.SampleRate != 44100 {
			return false
		}
	}
	for p := range c.Files {
		if in(ext(p), "cue", "log") {
			return true
		}
	}
	return false
}

func (p audioProfile) identity(c *Ctx) (artist, album, year string) {
	t := tags(c)
	var as, bs, ys []string
	for _, m := range t {
		as, bs, ys = append(as, m.Artist), append(bs, m.Album), append(ys, m.Year)
	}
	artist, album, year = mostCommon(as), mostCommon(bs), mostCommon(ys)
	ga, gb, gy := guessAlbum(c.Name)
	if artist == "" {
		artist = ga
	}
	if album == "" {
		album = gb
	}
	if year == "" {
		year = gy
	}
	return
}

func (p audioProfile) Name(c *Ctx, sub int) string {
	t := tags(c)
	team := teamTag(c.Team)
	if team == "" {
		if team = nameTeam(c.Name); team == "" {
			team = NOTAG
		}
	}
	artist, album, year := p.identity(c)
	switch sub {
	case subPodcast:
		date := year
		if m := regexp.MustCompile(`(?:19|20)\d\d[-._ ]\d\d(?:[-._ ]\d\d)?`).FindString(c.Name); m != "" {
			date = strings.NewReplacer("-", ".", "_", ".", " ", ".").Replace(m)
		}
		return joinParts([]string{words(album), date, audioFormat(t, c, false)}) + "-" + team
	case subSamples:
		return joinParts([]string{words(album), year, audioFormat(t, c, true)})
	}
	rip := ""
	if cdRip(t, c) {
		rip = "CD-Rip"
	}
	return joinParts([]string{words(artist), words(album), year, rip, audioFormat(t, c, false)}) + "-" + team
}

func (p audioProfile) Refusals(c *Ctx, sub int) []Issue {
	if r := noFile(c); r != nil {
		return r
	}
	out := archiveIssue(c)
	files := audioFiles(c)
	refused := map[string]bool{}
	for p := range c.Files {
		if in(ext(p), audioRefused...) {
			refused[strings.ToUpper(ext(p))] = true
		}
	}
	if len(files) == 0 {
		msg := "Aucun fichier audio accepté (FLAC, ALAC/AAC .m4a, WAV, WV, AIF, MP3, OGG, WMA)."
		if len(refused) > 0 {
			msg += " Formats refusés trouvés : " + strings.Join(keys(refused), ", ") + "."
		}
		return append(out, Issue{"no-audio-file", msg})
	}
	if len(refused) > 0 {
		out = append(out, Issue{"audio-format", "Formats audio refusés : " + strings.Join(keys(refused), ", ") + "."})
	}
	if !c.MediaInfo {
		out = append(out, Issue{"no-mediainfo", "MediaInfo n'est pas installé : débits et tags illisibles."})
	}
	t := tags(c)
	mins := map[string]int{"MP3": 320, "AAC": 256}
	if sub == subPodcast {
		mins = map[string]int{"MP3": 128, "AAC": 128}
	}
	low, codecs, rates := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range t {
		codecs[m.Codec] = true
		if !m.Lossless && m.Constant {
			rates[fmt.Sprint(m.Bitrate)] = true
			if min, ok := mins[m.Codec]; ok && m.Bitrate < min {
				low[fmt.Sprintf("%s %d kbps (minimum %d)", m.Codec, m.Bitrate, min)] = true
			}
		}
	}
	if len(low) > 0 {
		out = append(out, Issue{"low-bitrate", "Débit trop bas : " + strings.Join(keys(low), ", ") + "."})
	}
	if len(codecs) > 1 {
		out = append(out, Issue{"mixed-audio", "Un seul format par album : " + strings.Join(keys(codecs), ", ") + "."})
	} else if len(rates) > 1 {
		out = append(out, Issue{"mixed-audio", "Un seul débit par album : " + strings.Join(keys(rates), ", ") + " kbps."})
	}
	if len(files) == 1 && sub == subMusic {
		cue := false
		for p := range c.Files {
			cue = cue || ext(p) == "cue"
		}
		if !cue && len(t) == 1 && t[0].Duration > 0 && t[0].Duration < 20*60 {
			out = append(out, Issue{"needs-cue", "Un single n'est accepté qu'à partir de 20 minutes (ou une image avec .cue)."})
		}
	}
	return out
}

func (p audioProfile) Warnings(c *Ctx, sub int) []Issue {
	out := []Issue{
		{"no-transcode", "Pas de transcodage (MP3→FLAC, 128→320 kbps, stéréo→5.1), pas de rip de streaming gratuit."},
		{"discography", "Discographie : seulement complète et pour un artiste inactif."},
	}
	t := tags(c)
	if cdRip(t, c) {
		missing := []string{}
		hasCover, hasLog, hasCue := false, false, false
		for p := range c.Files {
			n := strings.ToLower(path.Base(p))
			hasCover = hasCover || n == "cover.jpg" || n == "cover.png" || n == "cover.jpeg"
			hasLog = hasLog || ext(p) == "log"
			hasCue = hasCue || ext(p) == "cue"
		}
		if !hasCover {
			missing = append(missing, "cover.jpg (500×500 min.)")
		}
		if !hasLog {
			missing = append(missing, "log EAC")
		}
		if !hasCue {
			missing = append(missing, ".cue")
		}
		if len(missing) > 0 {
			out = append(out, Issue{"cd-rip-missing", "CD-Rip incomplet : " + strings.Join(missing, ", ") + "."})
		}
		out = append(out, Issue{"cd-rip-links", "CD-Rip : indiquez le numéro de catalogue et un lien Discogs ou MusicBrainz dans la description."})
	}
	return out
}

type trackRow struct {
	f File
	m *mediainfo.Music
}

func (p audioProfile) tracks(c *Ctx, files []File) []trackRow {
	var out []trackRow
	for _, f := range files {
		if !in(ext(f.LocalPath), audioAccepted...) {
			continue
		}
		var m *mediainfo.Music
		if facts := c.Facts[f.LocalPath]; facts != nil {
			m = facts.Music
		}
		out = append(out, trackRow{f, m})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.m != nil && b.m != nil && a.m.Track != b.m.Track && path.Dir(a.f.TorrentPath) == path.Dir(b.f.TorrentPath) {
			return a.m.Track < b.m.Track
		}
		return a.f.TorrentPath < b.f.TorrentPath
	})
	return out
}

func (p audioProfile) NFO(c *Ctx, title string, files []File) string {
	artist, album, year := p.identity(c)
	t := tags(c)
	tracks := p.tracks(c, files)
	var total int64
	var dur float64
	for _, f := range files {
		total += f.Size
	}
	for _, tr := range tracks {
		if tr.m != nil {
			dur += tr.m.Duration
		}
	}
	source := "WEB"
	if cdRip(t, c) {
		source = "CD"
	}
	codec, bitrate, rate, bits := "-", "-", "-", ""
	if len(t) > 0 {
		codec = t[0].Codec
		if t[0].Bitrate > 0 {
			bitrate = fmt.Sprintf("%d kbps", t[0].Bitrate)
			if !t[0].Constant && !t[0].Lossless {
				bitrate += " (VBR)"
			}
		}
		if t[0].SampleRate > 0 {
			rate = fmt.Sprintf("%.1f kHz", float64(t[0].SampleRate)/1000)
		}
		if t[0].Lossless && t[0].Bits > 0 {
			bits = fmt.Sprintf("%d bit", t[0].Bits)
		}
	}
	rows := [][2]string{{"Artiste", artist}, {"Album", album}, {"Année", year}, {"Source", source}, {"Codec", codec}, {"Débit", bitrate}, {"Échantillonnage", rate}}
	if bits != "" {
		rows = append(rows, [2]string{"Résolution", bits})
	}
	rows = append(rows, [2]string{"Pistes", fmt.Sprint(len(tracks))}, [2]string{"Durée", clock(dur)}, [2]string{"Taille totale", HumanSize(total)})
	lines := []string{title, ""}
	for _, r := range rows {
		v := r[1]
		if v == "" {
			v = "-"
		}
		lines = append(lines, fmt.Sprintf("%s : %s", padDots(r[0]), v))
	}
	lines = append(lines, "", "Liste des pistes :")
	for i, tr := range tracks {
		name, d := stem(tr.f.TorrentPath), ""
		if tr.m != nil {
			if tr.m.Title != "" {
				name = tr.m.Title
			}
			d = clock(tr.m.Duration)
		}
		lines = append(lines, fmt.Sprintf("  %02d. %s  %s", i+1, name, d))
	}
	return strings.Join(lines, "\n") + "\n"
}

func padDots(label string) string {
	r := []rune(label + " ")
	for len(r) < 16 {
		r = append(r, '.')
	}
	return string(r)
}

func (p audioProfile) Description(c *Ctx, title string, files []File, sub int) string {
	artist, album, year := p.identity(c)
	t := tags(c)
	heading := album
	if artist != "" {
		heading = artist + " - " + album
	}
	lines := []string{image(""), "", "[center][h2]" + heading + "[/h2][/center]", "", "[h3]Présentation[/h3]", "", "", "[h3]Informations[/h3]"}
	if artist != "" {
		lines = append(lines, "[b]Artiste :[/b] "+artist)
	}
	lines = append(lines, "[b]Album :[/b] "+album)
	if year != "" {
		lines = append(lines, "[b]Année :[/b] "+year)
	}
	if len(t) > 0 {
		lines = append(lines, "[b]Format :[/b] "+strings.ReplaceAll(audioFormat(t, c, false), ".", " "))
	}
	if cdRip(t, c) {
		lines = append(lines, "[b]Source :[/b] CD", "[b]Numéro de catalogue :[/b] ", "[b]Discogs / MusicBrainz :[/b] ")
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	lines = append(lines, "[b]Taille totale :[/b] "+HumanSize(total), "", "[h3]Liste des pistes[/h3]", "[list=1]")
	for _, tr := range p.tracks(c, files) {
		name, d := stem(tr.f.TorrentPath), ""
		if tr.m != nil {
			if tr.m.Title != "" {
				name = tr.m.Title
			}
			d = " (" + clock(tr.m.Duration) + ")"
		}
		lines = append(lines, "[*]"+name+d)
	}
	lines = append(lines, "[/list]")
	return strings.Join(lines, "\n") + "\n"
}

func (p audioProfile) Hints(c *Ctx, sub int) map[string][]string {
	t := tags(c)
	if len(t) == 0 {
		return nil
	}
	labels := map[string]string{"AAC": "AAC (M4A)", "ALAC": "ALAC (M4A)", "AIFF": "AIF", "WV": "WavPack"}
	format := t[0].Codec
	if l, ok := labels[format]; ok {
		format = l
	}
	h := map[string][]string{"format": {format}, "type": {"Album"}}
	if cdRip(t, c) {
		h["source"] = []string{"CD"}
	}
	return h
}

func (audioProfile) Extra(c *Ctx, files []File) map[string]any { return nil }
