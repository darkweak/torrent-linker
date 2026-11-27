// Package match compares a torrent's file tree with a local item's files, by size.
package match

import (
	"path"
	"sort"
	"strings"
)

var DefaultIgnore = []string{
	"*.nfo", "*.url", "*.sfv", "thumbs.db", ".ds_store", "desktop.ini",
	"*.part", "*.parts", "*.!qb", "sample", "sample.*", "*-sample.*", "*.sample.*", ".pad",
}

// IgnoreList holds patterns for ignored files, matched case-insensitively
// against every path segment.
type IgnoreList []string

func (l IgnoreList) Matches(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		seg = strings.ToLower(seg)
		for _, pat := range l {
			if ok, _ := path.Match(strings.ToLower(pat), seg); ok {
				return true
			}
		}
	}
	return false
}

type Rules struct {
	SizeTolerance      float64 // relative, for the cheap pre-filter on total size
	MinPartialCoverage float64
	Ignore             IgnoreList
}

func DefaultRules() Rules {
	return Rules{SizeTolerance: 0.02, MinPartialCoverage: 0.5, Ignore: DefaultIgnore}
}

// Result maps torrent files onto local files.
type Result struct {
	Pairs    map[string]string `json:"pairs"`    // torrent path -> local path (both relative to their save path)
	Absent   []string          `json:"absent"`   // wanted torrent files with no local counterpart
	Skipped  []string          `json:"skipped"`  // ignored torrent files with no local counterpart
	Coverage float64           `json:"coverage"` // share of wanted bytes present locally
}

func (r Result) Full() bool { return len(r.Absent) == 0 && len(r.Pairs) > 0 }

// Unwanted lists every torrent file that will never be downloaded.
func (r Result) Unwanted() []string { return append(append([]string{}, r.Absent...), r.Skipped...) }

// Renames lists pairs whose torrent path differs from the local path.
func (r Result) Renames() map[string]string {
	out := map[string]string{}
	for t, l := range r.Pairs {
		if t != l {
			out[t] = l
		}
	}
	return out
}

// Compare pairs torrent files with local files of identical size; names, then
// folders, only break ties.
func Compare(local, torrent map[string]int64, ignore IgnoreList) Result {
	bySize := map[int64][]string{}
	for p, s := range local {
		bySize[s] = append(bySize[s], p)
	}
	for _, list := range bySize {
		sort.Strings(list)
	}
	tpaths := make([]string, 0, len(torrent))
	for p := range torrent {
		tpaths = append(tpaths, p)
	}
	// real content first so an ignored file never steals a same-size local file
	sort.Slice(tpaths, func(i, j int) bool {
		ii, ij := ignore.Matches(tpaths[i]), ignore.Matches(tpaths[j])
		if ii != ij {
			return !ii
		}
		return tpaths[i] < tpaths[j]
	})
	r := Result{Pairs: map[string]string{}}
	var wanted, present int64
	for _, tp := range tpaths {
		size := torrent[tp]
		ign := ignore.Matches(tp)
		if !ign {
			wanted += size
		}
		options := bySize[size]
		if len(options) == 0 {
			if ign {
				r.Skipped = append(r.Skipped, tp)
			} else {
				r.Absent = append(r.Absent, tp)
			}
			continue
		}
		best, bestScore := 0, [2]float64{-1, -1}
		for i, lp := range options {
			s := similarity(tp, lp)
			if s[0] > bestScore[0] || (s[0] == bestScore[0] && s[1] > bestScore[1]) {
				best, bestScore = i, s
			}
		}
		r.Pairs[tp] = options[best]
		bySize[size] = append(options[:best:best], options[best+1:]...)
		if !ign {
			present += size
		}
	}
	if wanted > 0 {
		r.Coverage = float64(present) / float64(wanted)
	} else {
		r.Coverage = 1
	}
	return r
}

// Match returns a Full match, or a Partial one above the minimum coverage.
func Match(local, torrent map[string]int64, rules Rules) (Result, bool) {
	r := Compare(local, torrent, rules.Ignore)
	if r.Full() || (len(r.Pairs) > 0 && r.Coverage >= rules.MinPartialCoverage) {
		return r, true
	}
	return r, false
}

// Plausible tells whether a candidate's advertised size is close enough to the
// item's to be worth downloading its .torrent.
func Plausible(candidate, item int64, tolerance float64) bool {
	if candidate <= 0 {
		return true // unknown size: let the file tree decide
	}
	d := float64(candidate - item)
	if d < 0 {
		d = -d
	}
	return d <= tolerance*float64(item)
}

func similarity(a, b string) [2]float64 {
	na, nb := strings.ToLower(path.Base(a)), strings.ToLower(path.Base(b))
	return [2]float64{ratio(na, nb), ratio(strings.ToLower(middle(a)), strings.ToLower(middle(b)))}
}

// middle: folders between the top one (named differently by each side) and the file.
func middle(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) <= 2 {
		return ""
	}
	return strings.Join(parts[1:len(parts)-1], "/")
}

// ratio is 2*LCS/(len(a)+len(b)), close to difflib's SequenceMatcher.ratio.
func ratio(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra)+len(rb) == 0 {
		return 1
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			if ra[i-1] == rb[j-1] {
				cur[j] = prev[j-1] + 1
			} else {
				cur[j] = max(prev[j], cur[j-1])
			}
		}
		prev, cur = cur, prev
	}
	return 2 * float64(prev[len(rb)]) / float64(len(ra)+len(rb))
}
