package upload

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// C411's software categories: Applications, Jeux Vidéo, Emulation and GPS.
// Their names are exempt from the dot rule; their NFOs state title, version,
// system, size, languages and install instructions.

var (
	downloaderRe  = regexp.MustCompile(`(?i)down\s?loader|(?:web|online|stub)[-_ .]?(?:setup|install\w*)|(?:setup|install\w*)[-_ .]?(?:web|online|stub)|net[-_ .]?install|bootstrapper`)
	versionRe     = regexp.MustCompile(`(?i)(?:^|[^\w])v?(\d+(?:\.\d+){1,3})(?:[^\w]|$)`)
	yearRe        = regexp.MustCompile(`(?:^|\D)((?:19|20)\d\d)(?:\D|$)`)
	systemsByExt  = map[string]string{"exe": "Windows", "msi": "Windows", "dmg": "macOS", "pkg": "macOS", "app": "macOS", "deb": "Linux", "rpm": "Linux", "appimage": "Linux", "apk": "Android", "xapk": "Android", "ipa": "iOS"}
	forbiddenTool = []string{"trainer", "trainers", "hacktool", "hacktools", "aimbot", "cheatengine"}
	keygenWords   = []string{"keygen", "keymaker", "serialfish"}
	crackWords    = []string{"crack", "cracked", "activator", "loader", "kmspico", "crackfix"}
	patchWords    = []string{"patch", "patcher"}
	installerExts = []string{"msi", "dmg", "pkg", "deb", "rpm", "apk", "xapk", "ipa", "appimage"}
	trustedTeams  = []string{"tenoke", "rune", "mephisto", "elamigos", "fitgirl", "dodi", "chovka", "armgddn", "empress", "kaos", "voices38", "linuxrulez"}
	supportExts   = []string{"txt", "nfo", "md", "rtf", "html", "htm", "xml", "json", "ini", "cfg", "log", "url", "jpg", "png", "sfv", "diz"}
)

func cleanTitle(s string) string {
	s = bracketsRe.ReplaceAllString(s, " ")
	s = versionRe.ReplaceAllString(s, " ")
	s = yearRe.ReplaceAllString(s, " ")
	s = regexp.MustCompile(`[._]+`).ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

func version(c *Ctx) string {
	if m := versionRe.FindStringSubmatch(c.Name); m != nil {
		return m[1]
	}
	return ""
}

func system(c *Ctx) string {
	count := map[string]int{}
	best := ""
	for p := range c.Files {
		if s, ok := systemsByExt[ext(p)]; ok {
			count[s]++
			if count[s] > count[best] {
				best = s
			}
		}
	}
	return best
}

func fileWords(c *Ctx) []string {
	ws := tokens(c.Name)
	for p := range c.Files {
		ws = append(ws, tokens(stem(p))...)
	}
	return ws
}

func hasWord(ws []string, list ...string) bool {
	for _, w := range ws {
		if in(w, list...) {
			return true
		}
	}
	return false
}

func downloaders(c *Ctx) []string {
	var out []string
	for p := range c.Files {
		if in(ext(p), "exe", "msi") && downloaderRe.MatchString(path.Base(p)) {
			out = append(out, path.Base(p))
		}
	}
	sort.Strings(out)
	return out
}

func forbiddenTools(c *Ctx, extra ...string) []string {
	var out []string
	for p := range c.Files {
		if hasWord(tokens(path.Base(p)), append(forbiddenTool, extra...)...) {
			out = append(out, path.Base(p))
		}
	}
	sort.Strings(out)
	return out
}

func softwareRefusals(c *Ctx, allowArchives bool, extraForbidden ...string) []Issue {
	if r := noFile(c); r != nil {
		return r
	}
	var out []Issue
	if !allowArchives {
		var bad []string
		for _, a := range archives(c) {
			bad = append(bad, a)
		}
		if len(bad) > 0 {
			out = append(out, Issue{"archive", "Archives interdites : " + strings.Join(bad, ", ") + " (sauf .cab d'installation et ZIP de textes)."})
		}
	}
	if d := downloaders(c); len(d) > 0 {
		out = append(out, Issue{"downloader", "Installeurs qui téléchargent le programme interdits : " + strings.Join(d, ", ") + "."})
	}
	if f := forbiddenTools(c, extraForbidden...); len(f) > 0 {
		out = append(out, Issue{"forbidden-tool", "Trainers et outils de triche interdits : " + strings.Join(f, ", ") + "."})
	}
	return out
}

func installer(c *Ctx) bool {
	for p := range c.Files {
		if in(ext(p), installerExts...) {
			return true
		}
		if ext(p) == "exe" && hasWord(tokens(stem(p)), "setup", "install", "installer", "inst") {
			return true
		}
	}
	return false
}

func softwareNFO(c *Ctx, title string, files []File, rows [][2]string) string {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	rows = append(rows, [2]string{"Taille", HumanSize(total)}, [2]string{"Installation", "(à rédiger en français)"})
	return nfoRows(title, rows, files)
}

func softwareDescription(title string, files []File, rows [][2]string) string {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	lines := []string{image(""), "", "[center][h2]" + title + "[/h2][/center]", "", "[h3]Présentation[/h3]", "", "", "[h3]Informations[/h3]"}
	for _, r := range rows {
		if r[1] != "" {
			lines = append(lines, "[b]"+r[0]+" :[/b] "+r[1])
		}
	}
	lines = append(lines, "[b]Taille :[/b] "+HumanSize(total), "", "[h3]Installation[/h3]", "")
	lines = append(lines, spoilerList(files)...)
	return strings.Join(lines, "\n") + "\n"
}

// ---- Applications ----

type appsProfile struct{}

func (appsProfile) Category() int           { return 4 }
func (appsProfile) MediaExts() []string     { return nil }
func (appsProfile) Inspect(c *Ctx) []string { return nil }

func (appsProfile) DefaultSub(c *Ctx) int {
	switch system(c) {
	case "Windows":
		return 27
	case "macOS":
		return 24
	case "Linux":
		return 23
	case "Android", "iOS":
		return 25
	}
	return 21
}

// releaseTags follows C411's table: keygen, else crack, else patch, else
// unlocked/preactivated; portable without installer.
func releaseTags(c *Ctx) []string {
	ws := fileWords(c)
	var tags []string
	switch {
	case hasWord(ws, keygenWords...):
		tags = append(tags, "KEYGEN")
	case hasWord(ws, crackWords...):
		tags = append(tags, "CRACK")
	case hasWord(ws, patchWords...):
		tags = append(tags, "PATCH")
	case hasWord(ws, "preactivated", "preactive"):
		tags = append(tags, "PREACTIVATED")
	default:
		tags = append(tags, "UNLOCKED")
	}
	if !installer(c) || hasWord(tokens(c.Name), "portable") {
		tags = append(tags, "PORTABLE")
	}
	return tags
}

func (p appsProfile) Name(c *Ctx, sub int) string {
	sys := system(c)
	if sys == "" {
		sys = "Windows"
	}
	name := strings.TrimSpace(cleanTitle(c.Name) + " " + version(c))
	tags := releaseTags(c)
	if sub == 25 || sub == 26 {
		e := ""
		for p := range c.Files {
			if in(ext(p), "apk", "xapk", "ipa") {
				e = strings.ToUpper(ext(p))
			}
		}
		return strings.TrimSpace(fmt.Sprintf("[%s] %s FR [%s]", sys, name, e))
	}
	return fmt.Sprintf("%s [%s FR %s]", name, sys, strings.Join(tags, " "))
}

func (appsProfile) Refusals(c *Ctx, sub int) []Issue { return softwareRefusals(c, false) }

func (appsProfile) Warnings(c *Ctx, sub int) []Issue {
	out := []Issue{{"release-type", "Type de release déduit des fichiers : " + strings.Join(releaseTags(c), ", ") + " (modifiez le nom si besoin)."}}
	if !hasWord(releaseTags(c), "PORTABLE") {
		out = append(out, Issue{"install-note", "Une note d'installation est obligatoire (sauf portable)."})
	}
	out = append(out, Issue{"no-alpha", "Pas d'alpha ni d'accès anticipé, pas de logiciel IPTV."},
		Issue{"older-version", "Une version plus ancienne de la même génération est retirée."})
	if hasWord(fileWords(c), "plugin", "extension", "addon") {
		out = append(out, Issue{"plugin-host", "Plugin : le logiciel hôte doit être sur C411, lien dans la description."})
	}
	return out
}

func (p appsProfile) rows(c *Ctx) [][2]string {
	return [][2]string{{"Titre", cleanTitle(c.Name)}, {"Version", version(c)}, {"Système", system(c)}, {"Langues", "Français"}, {"Activation", strings.Join(releaseTags(c), ", ")}}
}

func (p appsProfile) NFO(c *Ctx, title string, files []File) string {
	return softwareNFO(c, title, files, p.rows(c))
}
func (p appsProfile) Description(c *Ctx, title string, files []File, sub int) string {
	return softwareDescription(title, files, p.rows(c))
}
func (appsProfile) Hints(c *Ctx, sub int) map[string][]string {
	return map[string][]string{"langue": {"Français"}, "syst": {system(c)}}
}
func (appsProfile) Extra(c *Ctx, files []File) map[string]any { return nil }

// ---- Games ----

var consoleExts = map[int][]string{
	32: {"nsp", "xci", "nsz", "xcz", "nds", "3ds", "cia", "wbfs", "rvz", "iso", "gcm", "wux", "wua"},
	34: {"pkg", "iso", "cso", "bin", "cue", "chd", "vpk"},
	31: {"iso", "xex", "xbe"},
}

type gamesProfile struct{}

func (gamesProfile) Category() int           { return 5 }
func (gamesProfile) MediaExts() []string     { return nil }
func (gamesProfile) Inspect(c *Ctx) []string { return nil }

func (gamesProfile) DefaultSub(c *Ctx) int {
	exts := map[string]bool{}
	for p := range c.Files {
		exts[ext(p)] = true
	}
	switch {
	case exts["nsp"] || exts["xci"] || exts["nsz"] || exts["nds"] || exts["3ds"] || exts["cia"] || exts["wbfs"] || exts["rvz"]:
		return 32
	case exts["pkg"] || exts["cso"] || exts["vpk"]:
		return 34
	case exts["xex"] || exts["xbe"]:
		return 31
	case exts["apk"] || exts["ipa"]:
		return 33
	case exts["dmg"] || exts["app"]:
		return 30
	case exts["deb"] || exts["appimage"] || exts["sh"]:
		return 29
	}
	if hasWord(tokens(c.Name), "vr") {
		return 55
	}
	return 36
}

func trusted(c *Ctx) bool { return hasWord(tokens(c.Name), trustedTeams...) }

// gameType reads C411's naming table: trusted releases keep their name,
// otherwise portable/preactivated, GOG or DRM-free tags from the files.
func gameType(c *Ctx) (keep bool, tags []string, refuse string) {
	ws := fileWords(c)
	iso, setup, steam, crack, gog := false, false, false, false, false
	for p := range c.Files {
		n := strings.ToLower(path.Base(p))
		iso = iso || ext(p) == "iso"
		setup = setup || (ext(p) == "exe" && strings.HasPrefix(n, "setup"))
		steam = steam || strings.HasPrefix(n, "steam_api") || hasWord(tokens(n), "steamrip", "goldberg", "preactivated")
		gog = gog || strings.HasPrefix(n, "goggame-") || hasWord(tokens(n), "gog")
	}
	crack = hasWord(ws, "crack", "cracked", "crackfix")
	switch {
	case trusted(c) && (iso || setup):
		return true, nil, ""
	case trusted(c):
		return false, []string{"PORTABLE", "PREACTIVATED"}, ""
	case crack:
		return true, nil, ""
	case iso:
		return false, nil, "Un .iso de jeu PC n'est accepté que pour un crack, un repack ou une release scène : extrayez-le."
	case steam && !setup:
		return false, []string{"PORTABLE", "PREACTIVATED"}, ""
	case gog && !setup:
		return false, []string{"PORTABLE", "GOG"}, ""
	case gog:
		return false, []string{"GOG"}, ""
	case !setup:
		return false, []string{"PORTABLE", "DRM FREE"}, ""
	}
	return false, []string{"DRM FREE"}, ""
}

func (p gamesProfile) Name(c *Ctx, sub int) string {
	if _, consoles := consoleExts[sub]; consoles {
		console := map[int]string{32: "Switch", 34: "PS4", 31: "Xbox"}[sub]
		cont := ""
		for p := range c.Files {
			if in(ext(p), consoleExts[sub]...) {
				cont = strings.ToUpper(ext(p))
			}
		}
		return strings.TrimSpace(fmt.Sprintf("[%s]%s [EUR - FR] %s", console, cleanTitle(c.Name), cont))
	}
	keep, tags, _ := gameType(c)
	if keep {
		return c.Name
	}
	sys := map[int]string{29: "Linux", 30: "macOS", 33: "Android", 35: "Android"}[sub]
	if sys == "" {
		sys = "Windows"
	}
	name := cleanTitle(c.Name)
	if v := version(c); v != "" {
		name += " - " + v
	}
	var b strings.Builder
	if sub == 55 {
		b.WriteString("[VR] ")
	}
	if hasWord(tags, "GOG") {
		fmt.Fprintf(&b, "%s [FR - %s]", name, sys)
	} else {
		fmt.Fprintf(&b, "%s [%s - FR]", name, sys)
	}
	for _, t := range tags {
		b.WriteString("[" + t + "]")
	}
	return b.String()
}

func (gamesProfile) Refusals(c *Ctx, sub int) []Issue {
	_, console := consoleExts[sub]
	out := softwareRefusals(c, console, "hypervisor")
	if !console {
		if _, _, refuse := gameType(c); refuse != "" {
			out = append(out, Issue{"iso-not-allowed", refuse})
		}
	} else {
		bad := map[string]bool{}
		for p := range c.Files {
			e := ext(p)
			if e != "" && !in(e, consoleExts[sub]...) && !in(e, supportExts...) && !in(e, "rar", "zip", "7z") {
				bad[e] = true
			}
		}
		if len(bad) > 0 {
			out = append(out, Issue{"console-container", "Extensions non acceptées pour cette console : " + strings.Join(keys(bad), ", ") + "."})
		}
	}
	return out
}

func (gamesProfile) Warnings(c *Ctx, sub int) []Issue {
	out := []Issue{}
	if _, console := consoleExts[sub]; console {
		out = append(out, Issue{"one-per-console", "Une version par jeu et par console ; indiquez la région (PAL/EU, NTSC/US, NTSC-J)."})
	} else {
		keep, tags, _ := gameType(c)
		t := "nom d'origine conservé (scène, repack ou crack)"
		if !keep {
			t = strings.Join(tags, ", ")
		}
		out = append(out, Issue{"release-type", "Type de release déduit des fichiers : " + t + "."},
			Issue{"one-per-release", "Une release scène + un repack + une portable par release scène ; une seule version GOG."})
	}
	return out
}

func (p gamesProfile) rows(c *Ctx, sub int) [][2]string {
	sys := system(c)
	if c, ok := map[int]string{32: "Nintendo", 34: "Sony", 31: "Microsoft"}[sub]; ok {
		sys = c
	}
	return [][2]string{{"Titre", cleanTitle(c.Name)}, {"Version", version(c)}, {"Système", sys}, {"Langues", "Français"}}
}

func (p gamesProfile) NFO(c *Ctx, title string, files []File) string {
	return softwareNFO(c, title, files, p.rows(c, p.DefaultSub(c)))
}
func (p gamesProfile) Description(c *Ctx, title string, files []File, sub int) string {
	return softwareDescription(title, files, p.rows(c, sub))
}
func (gamesProfile) Hints(c *Ctx, sub int) map[string][]string {
	return map[string][]string{"langue": {"Français"}}
}
func (gamesProfile) Extra(c *Ctx, files []File) map[string]any { return nil }

// ---- Emulation ----

type emulationProfile struct{}

func (emulationProfile) Category() int           { return 6 }
func (emulationProfile) MediaExts() []string     { return nil }
func (emulationProfile) Inspect(c *Ctx) []string { return nil }

func (emulationProfile) DefaultSub(c *Ctx) int {
	for p := range c.Files {
		if in(ext(p), "exe", "dmg", "appimage", "deb", "apk") {
			return 37
		}
	}
	return 38
}

func (emulationProfile) Name(c *Ctx, sub int) string {
	if sub == 37 {
		sys := system(c)
		if sys == "" {
			sys = "Windows"
		}
		return strings.TrimSpace(cleanTitle(c.Name)+" "+version(c)) + " [" + sys + "]"
	}
	region := ""
	if m := regexp.MustCompile(`\((Europe|USA|Japan|World|France|EU|US|JP)[^)]*\)`).FindStringSubmatch(c.Name); m != nil {
		region = m[1]
	}
	if region == "" {
		region = "EUR"
	}
	return fmt.Sprintf("%s [%s - FR]", cleanTitle(c.Name), region)
}

func (emulationProfile) Refusals(c *Ctx, sub int) []Issue {
	allow := len(c.Files) > 50 // archives only in packs of more than 50 files
	out := softwareRefusals(c, allow)
	dirs := map[string]map[string]bool{}
	for p := range c.Files {
		d := path.Dir(p)
		if dirs[d] == nil {
			dirs[d] = map[string]bool{}
		}
		dirs[d][ext(p)] = true
	}
	for d, exts := range dirs {
		if exts["bin"] && !exts["cue"] {
			out = append(out, Issue{"bin-no-cue", "Un .bin doit être accompagné de son .cue (" + d + ")."})
		}
		if (exts["ccd"] || exts["sub"]) && !(exts["ccd"] && exts["img"] && exts["sub"]) {
			out = append(out, Issue{"clonecd-incomplete", "Image CloneCD incomplète : .ccd, .img et .sub requis (" + d + ")."})
		}
	}
	return out
}

func (emulationProfile) Warnings(c *Ctx, sub int) []Issue {
	return []Issue{{"retro-only", "Plateformes rétro (cartouches, disquettes, arcade) uniquement."},
		{"no-mixed-machines", "Ne pas mélanger plusieurs machines dans un pack (sauf MAME)."}}
}

func (p emulationProfile) NFO(c *Ctx, title string, files []File) string {
	return softwareNFO(c, title, files, [][2]string{{"Titre", cleanTitle(c.Name)}, {"Plateforme", ""}, {"Région", ""}, {"Langues", "Français"}})
}
func (p emulationProfile) Description(c *Ctx, title string, files []File, sub int) string {
	return softwareDescription(title, files, [][2]string{{"Titre", cleanTitle(c.Name)}, {"Langues", "Français"}})
}
func (emulationProfile) Hints(c *Ctx, sub int) map[string][]string { return nil }
func (emulationProfile) Extra(c *Ctx, files []File) map[string]any { return nil }

// ---- GPS ----

type gpsProfile struct{}

func (gpsProfile) Category() int           { return 7 }
func (gpsProfile) MediaExts() []string     { return nil }
func (gpsProfile) Inspect(c *Ctx) []string { return nil }

func (gpsProfile) DefaultSub(c *Ctx) int {
	if system(c) != "" {
		return 39
	}
	return 40
}

// Name: Marque.Zone.Année.Support (no team tag).
func (gpsProfile) Name(c *Ctx, sub int) string {
	year := ""
	if m := yearRe.FindStringSubmatch(c.Name); m != nil {
		year = m[1]
	}
	base := words(cleanTitle(c.Name))
	return joinParts([]string{base, year, system(c)})
}

func (gpsProfile) Refusals(c *Ctx, sub int) []Issue { return softwareRefusals(c, false) }
func (gpsProfile) Warnings(c *Ctx, sub int) []Issue {
	return []Issue{{"version-activation", "Indiquez la version et le mode d'activation."}}
}
func (gpsProfile) NFO(c *Ctx, title string, files []File) string {
	return softwareNFO(c, title, files, [][2]string{{"Titre", cleanTitle(c.Name)}, {"Version", version(c)}, {"Support", system(c)}})
}
func (gpsProfile) Description(c *Ctx, title string, files []File, sub int) string {
	return softwareDescription(title, files, [][2]string{{"Titre", cleanTitle(c.Name)}, {"Version", version(c)}, {"Support", system(c)}})
}
func (gpsProfile) Hints(c *Ctx, sub int) map[string][]string { return nil }
func (gpsProfile) Extra(c *Ctx, files []File) map[string]any { return nil }
