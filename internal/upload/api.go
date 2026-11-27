package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"torrentlinker/internal/release"
)

// C411 is the tracker's own API (Bearer key): category options, drafts, lookups.
type C411 struct {
	Base string // https://c411.org
	Key  string
	HTTP *http.Client

	mu   sync.Mutex
	opts map[int]optCache
}

type optCache struct {
	at    time.Time
	types []OptionType
}

func NewC411(base, key string) *C411 {
	return &C411{Base: strings.TrimRight(base, "/"), Key: key, HTTP: &http.Client{Timeout: 60 * time.Second}, opts: map[int]optCache{}}
}

var ErrDraftScope = errors.New("C411 refuse la clé API: elle doit avoir le droit « drafts:rw » (créez-la dans votre profil C411)")

func (c *C411) do(ctx context.Context, method, p string, body any, into any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TorrentLinker-NG/1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return ErrDraftScope
	case resp.StatusCode == 429:
		return fmt.Errorf("C411: trop de requêtes, réessayez dans %s s", resp.Header.Get("Retry-After"))
	case resp.StatusCode >= 300:
		msg := strings.TrimSpace(string(data))
		var e struct {
			Message string `json:"message"`
			Error   any    `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Message != "" {
			msg = e.Message
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("C411 %s: HTTP %d %s", p, resp.StatusCode, msg)
	}
	if into != nil {
		return json.Unmarshal(data, into)
	}
	return nil
}

// Options lists a subcategory's options (kept a day).
func (c *C411) Options(ctx context.Context, sub int) ([]OptionType, error) {
	c.mu.Lock()
	if oc, ok := c.opts[sub]; ok && time.Since(oc.at) < 24*time.Hour {
		c.mu.Unlock()
		return oc.types, nil
	}
	c.mu.Unlock()
	var payload struct {
		Data []struct {
			ID             int    `json:"id"`
			Name           string `json:"name"`
			AllowsMultiple bool   `json:"allowsMultiple"`
			IsRequired     bool   `json:"isRequired"`
			SortOrder      int    `json:"sortOrder"`
			Values         []struct {
				ID        int    `json:"id"`
				Value     string `json:"value"`
				SortOrder int    `json:"sortOrder"`
			} `json:"values"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/api/categories/%d/options", sub), nil, &payload); err != nil {
		return nil, err
	}
	var types []OptionType
	for _, o := range payload.Data {
		t := OptionType{ID: o.ID, Name: o.Name, Multiple: o.AllowsMultiple, Required: o.IsRequired}
		for _, v := range o.Values {
			t.Values = append(t.Values, OptionValue{v.ID, v.Value})
		}
		types = append(types, t)
	}
	c.mu.Lock()
	c.opts[sub] = optCache{time.Now(), types}
	c.mu.Unlock()
	return types, nil
}

// SaveDraft creates a draft (never published) and returns its id.
func (c *C411) SaveDraft(ctx context.Context, body map[string]any) (int, error) {
	var r struct {
		Data struct {
			ID json.Number `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/user/drafts", body, &r); err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(r.Data.ID.String())
	if err != nil {
		return 0, fmt.Errorf("réponse C411 inattendue (identifiant du brouillon absent)")
	}
	return id, nil
}

// Existing is a release the tracker already has.
type Existing struct {
	Title    string `json:"title"`
	Size     int64  `json:"size"`
	Seeders  int    `json:"seeders"`
	InfoHash string `json:"infohash"`
	URL      string `json:"url"`
}

// ByTMDb lists the releases C411 has of a TMDb id.
func (c *C411) ByTMDb(ctx context.Context, id int, kind string) ([]Existing, error) {
	var payload struct {
		Data []struct {
			Name     string `json:"name"`
			Title    string `json:"title"`
			Size     int64  `json:"size"`
			Seeders  int    `json:"seeders"`
			InfoHash string `json:"infoHash"`
		} `json:"data"`
	}
	q := url.Values{"tmdbId": {strconv.Itoa(id)}, "tmdbType": {kind}}
	if err := c.do(ctx, http.MethodGet, "/api/torrents/by-tmdb?"+q.Encode(), nil, &payload); err != nil {
		return nil, err
	}
	var out []Existing
	for _, x := range payload.Data {
		t := x.Name
		if t == "" {
			t = x.Title
		}
		out = append(out, Existing{Title: t, Size: x.Size, Seeders: x.Seeders, InfoHash: x.InfoHash})
	}
	return out, nil
}

// ---- TMDb ----

// TMDbClient names films and series in French. The key is a v3 API key or a v4 read token.
type TMDbClient struct {
	Key  string
	HTTP *http.Client
	Base string
}

func NewTMDb(key string) *TMDbClient {
	if key == "" {
		return nil
	}
	return &TMDbClient{Key: key, HTTP: &http.Client{Timeout: 20 * time.Second}, Base: "https://api.themoviedb.org/3"}
}

func (t *TMDbClient) get(ctx context.Context, p string, q url.Values, into any) error {
	if q == nil {
		q = url.Values{}
	}
	q.Set("language", "fr-FR")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, t.Base+p+"?"+q.Encode(), nil)
	if len(t.Key) > 40 {
		req.Header.Set("Authorization", "Bearer "+t.Key)
	} else {
		q.Set("api_key", t.Key)
		req.URL.RawQuery = q.Encode()
	}
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("TMDb: HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

var tmdbIDRe = regexp.MustCompile(`(?i)tmdb(?:id)?[-=: ]?(\d+)`)
var imdbIDRe = regexp.MustCompile(`\b(tt\d{7,9})\b`)

// Identify finds the film or series of a release name (ids in the name or .nfo first).
// Failures are silent: identification is a bonus.
func (t *TMDbClient) Identify(ctx context.Context, name string, nfos []string) *TMDb {
	if t == nil {
		return nil
	}
	info := release.Parse(name)
	kind := "movie"
	if info.Season > 0 || info.Episode > 0 || info.Pack {
		kind = "tv"
	}
	texts := []string{name}
	for _, p := range nfos {
		if b, err := readSmall(p); err == nil {
			texts = append(texts, b)
		}
	}
	id := 0
	for _, s := range texts {
		if m := tmdbIDRe.FindStringSubmatch(s); m != nil {
			id, _ = strconv.Atoi(m[1])
			break
		}
	}
	if id == 0 {
		for _, s := range texts {
			if m := imdbIDRe.FindStringSubmatch(s); m != nil {
				var r struct {
					Movie []struct{ ID int } `json:"movie_results"`
					TV    []struct{ ID int } `json:"tv_results"`
				}
				if t.get(ctx, "/find/"+m[1], url.Values{"external_source": {"imdb_id"}}, &r) == nil {
					if len(r.Movie) > 0 {
						id, kind = r.Movie[0].ID, "movie"
					} else if len(r.TV) > 0 {
						id, kind = r.TV[0].ID, "tv"
					}
				}
				break
			}
		}
	}
	if id == 0 && info.Title != "" {
		q := url.Values{"query": {info.Title}}
		if info.Year > 0 {
			if kind == "movie" {
				q.Set("year", strconv.Itoa(info.Year))
			} else {
				q.Set("first_air_date_year", strconv.Itoa(info.Year))
			}
		}
		var r struct {
			Results []struct{ ID int } `json:"results"`
		}
		if t.get(ctx, "/search/"+kind, q, &r) == nil && len(r.Results) > 0 {
			id = r.Results[0].ID
		}
	}
	if id == 0 {
		return nil
	}
	var raw map[string]any
	if t.get(ctx, fmt.Sprintf("/%s/%d", kind, id), nil, &raw) != nil {
		return nil
	}
	str := func(k string) string {
		s, _ := raw[k].(string)
		return s
	}
	out := &TMDb{ID: id, Type: kind, Overview: str("overview"), Raw: raw}
	if kind == "movie" {
		out.Title, out.OriginalTitle = str("title"), str("original_title")
		if d := str("release_date"); len(d) >= 4 {
			out.Year = d[:4]
		}
	} else {
		out.Title, out.OriginalTitle = str("name"), str("original_name")
		if d := str("first_air_date"); len(d) >= 4 {
			out.Year = d[:4]
		}
	}
	if p := str("poster_path"); p != "" {
		out.Poster = "https://image.tmdb.org/t/p/w500" + p
	}
	return out
}

func readSmall(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 256<<10))
	return string(b), err
}
