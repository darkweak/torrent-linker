package upload

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"torrentlinker/internal/mediainfo"
	"torrentlinker/internal/release"
)

// C411's Films & Vidéos category, the strictest: names are parsed by the *arr tools.

var (
	videoContainers  = []string{"mkv", "mp4", "m4v", "avi", "ts", "m2ts"}
	refusedVideo     = []string{"wmv", "mov", "swf", "flv", "rm", "rmvb", "webm", "mpg", "mpeg", "ogv", "3gp", "asf"}
	bannedTeams      = []string{"wawacity", "wawa", "kore", "k0re", "p2p", "rarbg", "fyr3n", "arkas", "r3z", "byplex", "webvision", "agroaqc"}
	forbiddenSources = regexp.MustCompile(`(?i)(?:^|[^a-z])(cam|camrip|hdcam|ts|telesync|hdts|scr|screener|dvdscr|md|dcprip|tc|telecine)(?:[^a-z]|$)`)
	minKbps          = map[string]int{"1080p x264": 2500, "1080p x265": 1200, "1080p AV1": 800, "2160p x265": 2800, "2160p AV1": 2200, "SD XVID": 1500}
	episodeRe        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[ ._-]?e(\d{1,3})`)
	tokenSplit       = regexp.MustCompile(`[^A-Za-z0-9]+`)
	frenchVariants   = []string{"VFF", "VFQ", "VFI", "VFB", "VOF", "TRUEFRENCH"}
)

const (
	subMovie      = 6
	subSeries     = 7
	subAnimSeries = 2
	subDocu       = 4
	subDocuSeries = 57
	subTVShow     = 5
	subConcert    = 3
	subClips      = 10
	subCollection = 54
)

type videoProfile struct{}

func (videoProfile) Category() int       { return 1 }
func (videoProfile) MediaExts() []string { return videoContainers }

func tokens(s string) []string {
	var out []string
	for _, t := range tokenSplit.Split(s, -1) {
		if t != "" {
			out = append(out, strings.ToLower(t))
		}
	}
	return out
}

func isDisc(c *Ctx) bool {
	for p := range c.Files {
		if ext(p) == "iso" {
			return true
		}
		for part := range strings.SplitSeq(strings.ToLower(p), "/") {
			if part == "bdmv" || part == "video_ts" {
				return true
			}
		}
	}
	return false
}

func videos(c *Ctx) []string {
	if isDisc(c) {
		return nil
	}
	var out []string
	for _, p := range c.paths() {
		if in(ext(p), videoContainers...) {
			out = append(out, p)
		}
	}
	return out
}

func mainVideo(c *Ctx) string {
	best := ""
	for _, p := range videos(c) {
		if best == "" || c.Files[p] > c.Files[best] {
			best = p
		}
	}
	return best
}

func (videoProfile) Inspect(c *Ctx) []string { return videos(c) }

func (videoProfile) DefaultSub(c *Ctx) int {
	info := release.Parse(c.Name)
	if info.Season > 0 || info.Episode > 0 || info.Pack {
		return subSeries
	}
	for _, p := range videos(c) {
		if episodeRe.MatchString(path.Base(p)) {
			return subSeries
		}
	}
	return subMovie
}

type videoGuess struct {
	title, year, source, pure string
	remux, web                bool
}

func guessVideo(c *Ctx) videoGuess {
	main := mainVideo(c)
	names := []string{c.Name}
	if main != "" {
		names = append(names, stem(main))
	}
	var g videoGuess
	info := release.Parse(c.Name)
	g.title = info.Title
	if info.Year > 0 {
		g.year = strconv.Itoa(info.Year)
	}
	if g.year == "" && main != "" {
		if y := release.Parse(stem(main)).Year; y > 0 {
			g.year = strconv.Itoa(y)
		}
	}
	all := strings.ToLower(strings.Join(names, " "))
	ts := tokens(all)
	has := func(t ...string) bool {
		for _, x := range ts {
			if in(x, t...) {
				return true
			}
		}
		return false
	}
	switch {
	case has("remux"):
		g.remux = true
	}
	switch {
	case strings.Contains(all, "uhd") && (has("bluray", "blu") || strings.Contains(all, "blu-ray")):
		g.source = "UHD.BluRay"
	case has("bluray", "bdrip", "brrip") || strings.Contains(all, "blu-ray"):
		g.source = "BluRay"
	case has("webrip"):
		g.source, g.web = "WEBRip", true
	case strings.Contains(all, "web-dl") || has("webdl", "web"):
		g.source, g.web = "WEB-DL", true
	case has("hdtv"):
		g.source = "HDTV"
	case has("pdtv", "sdtv"):
		g.source = "PDTV"
	case has("dvdrip"):
		g.source = "DVDRip"
	case has("dvd"):
		g.source = "DVD"
	}
	if isDisc(c) {
		g.pure = "BDMV"
		for p := range c.Files {
			if ext(p) == "iso" {
				g.pure = "ISO"
			}
			if strings.Contains(strings.ToLower(p), "video_ts") {
				g.pure = "VIDEO_TS"
			}
		}
	} else if g.remux {
		g.pure = "REMUX"
	}
	return g
}

func (p videoProfile) facts(c *Ctx) *mediainfo.Facts {
	if m := mainVideo(c); m != "" {
		if f := c.Facts[m]; f != nil && f.Width > 0 {
			return f
		}
	}
	return nil
}

func hdrTag(f *mediainfo.Facts) string {
	switch {
	case f == nil:
		return ""
	case f.HDR10Plus:
		return "HDR10PLUS"
	case (f.DVProfile == 7 || f.DVProfile == 8) && f.HDR10:
		return "DV.HDR10"
	case f.DVProfile > 0:
		return "DV"
	case f.HDR10:
		return "HDR10"
	case f.HLG:
		return "HDR"
	}
	return ""
}

// audioTag: the French track with most channels (lossy), or the lossless one
// with most channels in any language: "EAC3.ATMOS.7.1".
func audioTag(f *mediainfo.Facts) string {
	if f == nil || len(f.Audio) == 0 {
		return ""
	}
	better := func(a, b *mediainfo.Audio) bool {
		return b == nil || a.Channels > b.Channels || (a.Channels == b.Channels && a.Bitrate > b.Bitrate)
	}
	var fr, lossless, any *mediainfo.Audio
	for i := range f.Audio {
		a := &f.Audio[i]
		if a.French && better(a, fr) {
			fr = a
		}
		if a.Lossless && better(a, lossless) {
			lossless = a
		}
		if better(a, any) {
			any = a
		}
	}
	t := fr
	if lossless != nil && (fr == nil || lossless.Channels >= fr.Channels) {
		t = lossless
	}
	if t == nil {
		t = any
	}
	codec := strings.ToUpper(strings.ReplaceAll(t.Codec, "-", "."))
	parts := []string{codec}
	if t.Atmos {
		parts = append(parts, "ATMOS")
	}
	if t.Layout != "" {
		parts = append(parts, t.Layout)
	}
	return strings.Join(parts, ".")
}

func codecTag(f *mediainfo.Facts, g videoGuess, c *Ctx) string {
	if f == nil {
		ts := tokens(c.Name)
		for _, t := range ts {
			switch t {
			case "x264", "h264", "avc":
				return "x264"
			case "x265", "h265", "hevc":
				return "x265"
			case "av1":
				return "AV1"
			}
		}
		return ""
	}
	if g.pure != "" {
		return f.VideoCodec
	}
	if f.Encoder != "" {
		return f.Encoder
	}
	if g.source == "WEB-DL" {
		if f.VideoCodec == "AVC" {
			return "H264"
		}
		if f.VideoCodec == "HEVC" {
			return "H265"
		}
	}
	switch f.VideoCodec {
	case "AVC":
		return "x264"
	case "HEVC":
		return "x265"
	}
	return f.VideoCodec
}

// languageTag: VFF, VFQ…, MULTI.VFF with other languages, MULTI.VF2 for VFF+VFQ,
// VOSTFR with only full French subtitles, MUET without audio.
func languageTag(f *mediainfo.Facts, name string) string {
	named := ""
	for _, t := range tokens(name) {
		if in(strings.ToUpper(t), frenchVariants...) {
			named = strings.ToUpper(t)
		}
	}
	if f == nil {
		return named
	}
	variants := map[string]bool{}
	others := false
	for _, a := range f.Audio {
		if a.French {
			variants[a.Variant] = true
		} else if a.Language != "" {
			others = true
		}
	}
	if len(variants) > 0 {
		if variants["VFF"] && variants["VFQ"] {
			return "MULTI.VF2"
		}
		v := keys(variants)[0]
		if named != "" && len(variants) == 1 {
			v = named
		}
		if others {
			return "MULTI." + v
		}
		return v
	}
	if len(f.Audio) == 0 && f.Width > 0 {
		return "MUET"
	}
	for _, s := range f.Subtitles {
		if s.FullFrench {
			return "VOSTFR"
		}
	}
	return named
}

// episodes: S01E02, S01 for a season, S01S03 for several.
func episodes(c *Ctx) string {
	seasons := map[int]map[int]bool{}
	for _, p := range videos(c) {
		if m := episodeRe.FindStringSubmatch(path.Base(p)); m != nil {
			s, _ := strconv.Atoi(m[1])
			e, _ := strconv.Atoi(m[2])
			if seasons[s] == nil {
				seasons[s] = map[int]bool{}
			}
			seasons[s][e] = true
		}
	}
	if len(seasons) == 0 {
		info := release.Parse(c.Name)
		switch {
		case info.Pack && info.Season == 0:
			return "INTEGRALE"
		case info.Season > 0 && info.Episode > 0:
			return fmt.Sprintf("S%02dE%02d", info.Season, info.Episode)
		case info.Season > 0:
			return fmt.Sprintf("S%02d", info.Season)
		}
		return ""
	}
	var ss []int
	for s := range seasons {
		ss = append(ss, s)
	}
	sort.Ints(ss)
	if len(ss) > 1 {
		return fmt.Sprintf("S%02dS%02d", ss[0], ss[len(ss)-1])
	}
	if len(seasons[ss[0]]) == 1 {
		for e := range seasons[ss[0]] {
			return fmt.Sprintf("S%02dE%02d", ss[0], e)
		}
	}
	return fmt.Sprintf("S%02d", ss[0])
}

func missingEpisodes(c *Ctx) []string {
	seasons := map[int][]int{}
	for _, p := range videos(c) {
		if m := episodeRe.FindStringSubmatch(path.Base(p)); m != nil {
			s, _ := strconv.Atoi(m[1])
			e, _ := strconv.Atoi(m[2])
			seasons[s] = append(seasons[s], e)
		}
	}
	var gaps []string
	for s, eps := range seasons {
		if len(eps) < 2 {
			continue
		}
		sort.Ints(eps)
		have := map[int]bool{}
		for _, e := range eps {
			have[e] = true
		}
		for e := 1; e < eps[len(eps)-1]; e++ {
			if !have[e] {
				gaps = append(gaps, fmt.Sprintf("S%02dE%02d", s, e))
			}
		}
	}
	sort.Strings(gaps)
	return gaps
}

func (p videoProfile) team(c *Ctx) string {
	if t := teamTag(c.Team); t != "" {
		return t
	}
	if m := mainVideo(c); m != "" {
		if t := nameTeam(stem(m)); t != "" {
			return t
		}
	}
	if t := nameTeam(c.Name); t != "" {
		return t
	}
	return NOTAG
}

func (p videoProfile) Name(c *Ctx, sub int) string {
	f := p.facts(c)
	g := guessVideo(c)
	title := g.title
	if c.TMDb != nil && c.TMDb.Title != "" {
		title = c.TMDb.Title
	}
	year := g.year
	if year == "" && c.TMDb != nil {
		year = c.TMDb.Year
	}
	res := ""
	if f != nil {
		res = f.Resolution
	} else {
		for _, t := range tokens(c.Name) {
			if in(t, "2160p", "1080p", "720p") {
				res = t
			}
		}
	}
	if res == "SD" {
		res = ""
	}
	source := g.source
	if source == "BluRay" && res == "2160p" {
		source = "UHD.BluRay"
	}
	picture := []string{res, source, g.pure, hdrTag(f)}
	audio := audioTag(f)
	codec := codecTag(f, g, c)
	lang := languageTag(f, c.Name)
	tech := append(append(picture, audio), codec)
	var parts []string
	switch sub {
	case subClips, subConcert:
		parts = append([]string{strings.ToUpper(words(title)), year}, tech...)
	case subCollection:
		parts = append([]string{words(title), "COLLECTION", year, lang}, tech...)
	case subTVShow:
		parts = append([]string{words(title), episodes(c), year, lang}, tech...)
	case subSeries, subAnimSeries, subDocuSeries:
		parts = []string{words(title), year}
		if sub == subDocuSeries {
			parts = append(parts, "DOC")
		}
		parts = append(append(parts, episodes(c), lang), tech...)
	default:
		parts = []string{words(title), year}
		if sub == subDocu {
			parts = append(parts, "DOC")
		}
		parts = append(append(parts, lang), tech...)
	}
	return joinParts(parts) + "-" + p.team(c)
}

func joinParts(parts []string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ".")
}

func (p videoProfile) Refusals(c *Ctx, sub int) []Issue {
	if r := noFile(c); r != nil {
		return r
	}
	var out []Issue
	if !c.MediaInfo {
		out = append(out, Issue{"no-mediainfo", "MediaInfo n'est pas installé : le NFO vidéo ne peut pas être produit."})
	}
	out = append(out, archiveIssue(c)...)
	var vids []string
	bad := map[string]bool{}
	for p := range c.Files {
		e := ext(p)
		if in(e, videoContainers...) || in(e, refusedVideo...) {
			vids = append(vids, p)
		}
		if in(e, refusedVideo...) {
			bad[strings.ToUpper(e)] = true
		}
	}
	if len(vids) == 0 && !isDisc(c) {
		return append(out, Issue{"no-video-file", "Aucun fichier vidéo accepté (MKV, MP4, M4V, AVI, TS, M2TS, BDMV, ISO)."})
	}
	if len(bad) > 0 {
		out = append(out, Issue{"bad-container", "Conteneurs refusés : " + strings.Join(keys(bad), ", ") + "."})
	}
	banned := map[string]bool{}
	for _, n := range append([]string{c.Full}, vids...) {
		for _, t := range tokens(path.Base(n)) {
			if in(t, bannedTeams...) {
				banned[strings.ToUpper(t)] = true
			}
		}
	}
	if len(banned) > 0 {
		out = append(out, Issue{"banned-team", "Team bannie sur C411 : " + strings.Join(keys(banned), ", ") + "."})
	}
	gpu, low := map[string]bool{}, map[string]bool{}
	noFrench := ""
	specs := map[string]bool{}
	var unreadable []string
	for _, v := range videos(c) {
		f := c.Facts[v]
		if f == nil || f.Width == 0 {
			if c.MediaInfo {
				unreadable = append(unreadable, path.Base(v))
			}
			continue
		}
		if f.GPUEncoder != "" {
			gpu[f.GPUEncoder] = true
		}
		label := f.Encoder
		if label == "" && (f.VideoCodec == "AV1" || f.VideoCodec == "XVID") {
			label = f.VideoCodec
		}
		res := f.Resolution
		if label == "XVID" {
			res = "SD"
		}
		if label != "" && f.VideoBitrate > 0 {
			if min, ok := minKbps[res+" "+label]; ok && f.VideoBitrate < min {
				low[fmt.Sprintf("%s %s à %d kb/s (minimum %d)", res, label, f.VideoBitrate, min)] = true
			}
		}
		french := false
		for _, a := range f.Audio {
			french = french || a.French
		}
		for _, s := range f.Subtitles {
			french = french || s.FullFrench
		}
		if !french && noFrench == "" {
			noFrench = path.Base(v)
		}
		specs[f.Resolution+" "+f.VideoCodec] = true
	}
	if len(unreadable) > 0 {
		sort.Strings(unreadable)
		out = append(out, Issue{"unreadable", "MediaInfo ne trouve aucun flux vidéo (fichier corrompu ou incomplet ?) : " + strings.Join(unreadable, ", ") + "."})
	}
	if len(gpu) > 0 {
		out = append(out, Issue{"gpu-encoder", "Encodage GPU interdit : " + strings.Join(keys(gpu), ", ") + "."})
	}
	if len(low) > 0 {
		out = append(out, Issue{"low-video-bitrate", "Débit vidéo trop bas : " + strings.Join(keys(low), ", ") + "."})
	}
	if noFrench != "" {
		out = append(out, Issue{"no-french", "Ni piste audio française ni sous-titres français complets : " + noFrench + "."})
	}
	if len(specs) > 1 {
		out = append(out, Issue{"mixed-pack", "Les fichiers du pack n'ont pas les mêmes caractéristiques : " + strings.Join(keys(specs), ", ") + "."})
	}
	return out
}

func (p videoProfile) Warnings(c *Ctx, sub int) []Issue {
	var out []Issue
	if c.TMDb != nil && c.TMDb.Title != "" {
		out = append(out, Issue{"french-title", "Le nom doit porter le titre français : « " + c.TMDb.Title + " » d'après TMDb."})
	} else {
		out = append(out, Issue{"french-title", "Le nom doit porter le titre français de l'œuvre (vérifiez-le)."})
	}
	if forbiddenSources.MatchString(c.Full) {
		out = append(out, Issue{"forbidden-source", "Source interdite probable (CAM, TS, SCR…) d'après le nom."})
	} else {
		out = append(out, Issue{"forbidden-source", "Sources interdites : CAM, TS, SCR, encodage d'encodage, upscale, transcodage Plex, film encore en salle."})
	}
	if guessVideo(c).web {
		out = append(out, Issue{"web-platform", "Source WEB : indiquez la plateforme VOD dans la description, sinon l'upload est refusé."})
	}
	if sub == subSeries || sub == subAnimSeries || sub == subDocuSeries {
		if gaps := missingEpisodes(c); len(gaps) > 0 {
			out = append(out, Issue{"incomplete-season", "Saison incomplète, épisodes manquants : " + strings.Join(gaps, ", ") + "."})
		}
	}
	for _, t := range tokens(c.Full) {
		if t == "mickey" {
			out = append(out, Issue{"mickey-tag", "MICKEY est un detag connu : vérifiez la team d'origine."})
		}
	}
	out = append(out, Issue{"slots", "Doublons : la release doit occuper un slot libre ou battre l'actuelle (guide des slots C411)."})
	return out
}

func (p videoProfile) known(c *Ctx, files []File) []struct {
	f File
	m *mediainfo.Facts
} {
	var out []struct {
		f File
		m *mediainfo.Facts
	}
	for _, f := range files {
		if m := c.Facts[f.LocalPath]; m != nil {
			out = append(out, struct {
				f File
				m *mediainfo.Facts
			}{f, m})
		}
	}
	return out
}

func (p videoProfile) NFO(c *Ctx, title string, files []File) string {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	lines := []string{title, "", fmt.Sprintf("Fichiers ....... : %d", len(files)), "Taille totale .. : " + HumanSize(total)}
	known := p.known(c, files)
	if len(known) > 0 {
		var dur float64
		for _, k := range known {
			dur += k.m.Duration
		}
		lines = append(lines, "Durée .......... : "+clock(dur), "")
		shown := known
		if len(known) > 10 {
			shown = known[:1] // a pack of more than ten may list its first only
		}
		for _, k := range shown {
			lines = append(lines, strings.TrimSpace(mediainfo.WithFileName(k.m.Text, path.Base(k.f.TorrentPath))), "")
		}
	} else {
		lines = append(append(lines, ""), fileList(files)...)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

func (p videoProfile) Description(c *Ctx, title string, files []File, sub int) string {
	heading := guessVideo(c).title
	img, overview := "", ""
	if c.TMDb != nil {
		heading, img, overview = c.TMDb.Title, c.TMDb.Poster, c.TMDb.Overview
	}
	lines := []string{image(img), "", "[center][h2]" + heading + "[/h2][/center]", "", "[h3]Synopsis[/h3]", overview, "", "[h3]Informations[/h3]"}
	if c.TMDb != nil && c.TMDb.OriginalTitle != "" {
		lines = append(lines, "[b]Titre original :[/b] "+c.TMDb.OriginalTitle)
	}
	if c.TMDb != nil && c.TMDb.Year != "" {
		lines = append(lines, "[b]Année :[/b] "+c.TMDb.Year)
	}
	known := p.known(c, files)
	if len(known) > 0 {
		f := known[0].m
		var dur float64
		for _, k := range known {
			dur += k.m.Duration
		}
		v := fmt.Sprintf("[b]Vidéo :[/b] %s %s", f.VideoCodec, f.Resolution)
		if f.VideoBitrate > 0 {
			v += fmt.Sprintf(", %d kb/s", f.VideoBitrate)
		}
		lines = append(lines, "[b]Conteneur :[/b] "+f.Container, "[b]Durée :[/b] "+clock(dur), v)
		for _, a := range f.Audio {
			at := "[b]Audio :[/b] " + a.Codec + " " + a.Layout
			if a.Atmos {
				at += " Atmos"
			}
			lang := strings.ToUpper(a.Language)
			if lang == "" {
				lang = "?"
			}
			lines = append(lines, at+" "+lang)
		}
		for _, s := range f.Subtitles {
			kind := "complets"
			if s.Forced {
				kind = "forcés"
			} else if s.SDH {
				kind = "SDH"
			}
			lang := strings.ToUpper(s.Language)
			if lang == "" {
				lang = "?"
			}
			lines = append(lines, fmt.Sprintf("[b]Sous-titres :[/b] %s (%s, %s)", lang, s.Format, kind))
		}
	}
	if guessVideo(c).web {
		lines = append(lines, "[b]Plateforme VOD :[/b] ")
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	lines = append(lines, fmt.Sprintf("[b]Fichiers :[/b] %d", len(files)), "[b]Taille totale :[/b] "+HumanSize(total))
	return strings.Join(lines, "\n") + "\n"
}

func (p videoProfile) Hints(c *Ctx, sub int) map[string][]string {
	f := p.facts(c)
	if f == nil {
		return nil
	}
	g := guessVideo(c)
	lang := languageTag(f, c.Name)
	langs := map[string][]string{"VFF": {"VFF", "Français"}, "VOF": {"VFF"}, "VFI": {"VFF"}, "VFB": {"VFF"}, "VFQ": {"VFQ", "Québécois"},
		"MULTI.VFF": {"MULTI"}, "MULTI.VFQ": {"MULTI"}, "MULTI.VF2": {"MULTI"}, "VOSTFR": {"VOSTFR"}, "MUET": {"Muet"}}
	return map[string][]string{
		"langue": langs[lang], "qualit": {f.Resolution}, "résolution": {f.Resolution}, "resolution": {f.Resolution},
		"source": {g.source}, "codec": {codecTag(f, g, c), f.VideoCodec},
	}
}

func (p videoProfile) Extra(c *Ctx, files []File) map[string]any {
	known := p.known(c, files)
	extra := map[string]any{}
	if len(known) > 0 {
		var texts []string
		for i, k := range known {
			if i >= 10 {
				break
			}
			texts = append(texts, strings.TrimSpace(mediainfo.WithFileName(k.m.Text, path.Base(k.f.TorrentPath))))
		}
		extra["mediainfo"] = strings.Join(texts, "\n\n")
	}
	if c.TMDb != nil && c.TMDb.Raw != nil {
		raw := map[string]any{}
		maps.Copy(raw, c.TMDb.Raw)
		raw["media_type"] = c.TMDb.Type
		extra["tmdbData"] = raw
	}
	return extra
}
