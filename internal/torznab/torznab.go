// Package torznab talks to Torznab indexers (Prowlarr, Jackett, native trackers):
// caps, searches and .torrent downloads, each paced per indexer.
package torznab

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Mode string

const (
	ModeSearch Mode = "search"
	ModeMovie  Mode = "movie"
	ModeTV     Mode = "tvsearch"
	ModeMusic  Mode = "music"
	ModeBook   Mode = "book"
)

type Query struct {
	Mode       Mode
	Q          string
	Categories []int
	IMDbID     string // without "tt"
	TMDbID     string
	Season     int
	Episode    int
	Limit      int
	Offset     int
}

func (q Query) Params() url.Values {
	v := url.Values{}
	mode := q.Mode
	if mode == "" {
		mode = ModeSearch
	}
	v.Set("t", string(mode))
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if len(q.Categories) > 0 {
		s := make([]string, len(q.Categories))
		for i, c := range q.Categories {
			s[i] = strconv.Itoa(c)
		}
		v.Set("cat", strings.Join(s, ","))
	}
	if q.IMDbID != "" {
		v.Set("imdbid", q.IMDbID)
	}
	if q.TMDbID != "" {
		v.Set("tmdbid", q.TMDbID)
	}
	if q.Season > 0 {
		v.Set("season", strconv.Itoa(q.Season))
	}
	if q.Episode > 0 {
		v.Set("ep", strconv.Itoa(q.Episode))
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	return v
}

func (q Query) String() string {
	parts := []string{string(q.Mode)}
	if q.IMDbID != "" {
		parts = append(parts, "imdb=tt"+q.IMDbID)
	}
	if q.TMDbID != "" {
		parts = append(parts, "tmdb="+q.TMDbID)
	}
	if q.Q != "" {
		parts = append(parts, strconv.Quote(q.Q))
	}
	if q.Season > 0 {
		parts = append(parts, fmt.Sprintf("S%02d", q.Season))
	}
	if q.Episode > 0 {
		parts = append(parts, fmt.Sprintf("E%02d", q.Episode))
	}
	return strings.Join(parts, " ")
}

type Candidate struct {
	Title       string    `json:"title"`
	GUID        string    `json:"guid"`
	DownloadURL string    `json:"-"`
	DetailsURL  string    `json:"details_url"`
	Size        int64     `json:"size"`
	Seeders     int       `json:"seeders"`
	Leechers    int       `json:"leechers"`
	Grabs       int       `json:"grabs"`
	InfoHash    string    `json:"infohash"`
	Categories  []int     `json:"categories"`
	PublishedAt time.Time `json:"published_at"`
	Freeleech   bool      `json:"freeleech"`
	Indexer     string    `json:"indexer"`
}

// Key identifies a candidate across searches without exposing the API key.
func (c Candidate) Key() string {
	if c.InfoHash != "" {
		return "ih:" + strings.ToLower(c.InfoHash)
	}
	id := c.GUID
	if id == "" {
		id = stripKey(c.DownloadURL)
	}
	sum := sha1.Sum([]byte(id))
	return "g:" + hex.EncodeToString(sum[:8])
}

type Caps struct {
	Modes      map[Mode]map[string]bool `json:"modes"`
	Categories map[int]string           `json:"categories"`
}

var (
	ErrKeyRefused = errors.New("clé API refusée par l'indexeur")
	ErrMagnetOnly = errors.New("l'indexeur ne fournit qu'un lien magnet: un .torrent est nécessaire pour vérifier les fichiers")
)

type RateLimited struct{ RetryAfter time.Duration }

func (e *RateLimited) Error() string {
	return fmt.Sprintf("limite de requêtes atteinte, nouvel essai dans %s", e.RetryAfter.Round(time.Second))
}

type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

// Config is what the engine knows about an indexer.
type Config struct {
	ID          int64
	Name        string
	URL         string
	APIKey      string
	MinInterval time.Duration // between two requests
	HourlyLimit int           // 0: unlimited
}

// Client is a paced Torznab client. One per indexer; safe for concurrent use.
type Client struct {
	cfg      Config
	http     *http.Client
	cacheDir string

	mu       sync.Mutex
	next     time.Time
	window   []time.Time // request times within the last hour
	blocked  time.Time   // until when a Retry-After holds us
	capsOnce sync.Mutex
	caps     *Caps
}

func New(cfg Config, cacheDir string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = 2 * time.Second
	}
	return &Client{cfg: cfg, http: hc, cacheDir: cacheDir}
}

func (c *Client) Config() Config { return c.cfg }

// BlockedUntil reports a Retry-After still in force.
func (c *Client) BlockedUntil() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.blocked
}

// wait reserves the next request slot, honouring interval, hourly budget and Retry-After.
func (c *Client) wait(ctx context.Context) error {
	for {
		c.mu.Lock()
		now := time.Now()
		at := c.next
		if c.blocked.After(at) {
			at = c.blocked
		}
		cut := now.Add(-time.Hour)
		for len(c.window) > 0 && c.window[0].Before(cut) {
			c.window = c.window[1:]
		}
		if c.cfg.HourlyLimit > 0 && len(c.window) >= c.cfg.HourlyLimit {
			if t := c.window[0].Add(time.Hour); t.After(at) {
				at = t
			}
		}
		if !at.After(now) {
			c.next = now.Add(c.cfg.MinInterval)
			c.window = append(c.window, now)
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
		t := time.NewTimer(time.Until(at))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (c *Client) endpoint(params url.Values) string {
	u := c.cfg.URL
	params.Set("apikey", c.cfg.APIKey)
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + params.Encode()
}

func (c *Client) get(ctx context.Context, rawURL string) ([]byte, *http.Response, error) {
	var lastErr error
	for attempt := range 3 {
		if err := c.wait(ctx); err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", "TorrentLinker-NG/1.0")
		resp, err := c.http.Do(req)
		if err != nil {
			if strings.Contains(err.Error(), "unsupported protocol scheme \"magnet\"") {
				return nil, nil, ErrMagnetOnly
			}
			lastErr = errors.New(c.redact(err.Error()))
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 3 * time.Second):
			}
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		switch {
		case resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == 503 && resp.Header.Get("Retry-After") != ""):
			ra := retryAfter(resp.Header.Get("Retry-After"))
			c.mu.Lock()
			c.blocked = time.Now().Add(ra)
			c.mu.Unlock()
			return nil, resp, &RateLimited{ra}
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return nil, resp, ErrKeyRefused
		case resp.StatusCode >= 500:
			lastErr = &HTTPError{resp.StatusCode, c.redact(snippet(body))}
			continue
		case resp.StatusCode >= 400:
			return nil, resp, &HTTPError{resp.StatusCode, c.redact(snippet(body))}
		}
		return body, resp, nil
	}
	return nil, nil, lastErr
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func (c *Client) redact(s string) string {
	if c.cfg.APIKey == "" {
		return s
	}
	return strings.ReplaceAll(s, c.cfg.APIKey, "***")
}

func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
		return time.Duration(n * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
		return 0
	}
	return 60 * time.Second
}

// ---- caps ----

type xmlCaps struct {
	Searching struct {
		Modes []struct {
			XMLName         xml.Name
			Available       string `xml:"available,attr"`
			SupportedParams string `xml:"supportedParams,attr"`
		} `xml:",any"`
	} `xml:"searching"`
	Categories []xmlCat `xml:"categories>category"`
}

type xmlCat struct {
	ID   int      `xml:"id,attr"`
	Name string   `xml:"name,attr"`
	Subs []xmlCat `xml:"subcat"`
}

var modeTags = map[string]Mode{"search": ModeSearch, "tv-search": ModeTV, "movie-search": ModeMovie, "music-search": ModeMusic, "audio-search": ModeMusic, "book-search": ModeBook}

func ParseCaps(body []byte) (*Caps, error) {
	var x xmlCaps
	if err := xml.Unmarshal(body, &x); err != nil {
		return nil, fmt.Errorf("caps illisibles: %w", err)
	}
	caps := &Caps{Modes: map[Mode]map[string]bool{}, Categories: map[int]string{}}
	for _, m := range x.Searching.Modes {
		mode, ok := modeTags[m.XMLName.Local]
		if !ok || m.Available != "yes" {
			continue
		}
		params := map[string]bool{}
		for p := range strings.SplitSeq(m.SupportedParams, ",") {
			if p = strings.TrimSpace(p); p != "" {
				params[p] = true
			}
		}
		caps.Modes[mode] = params
	}
	var add func(list []xmlCat, prefix string)
	add = func(list []xmlCat, prefix string) {
		for _, cat := range list {
			name := cat.Name
			if prefix != "" {
				name = prefix + " / " + name
			}
			caps.Categories[cat.ID] = name
			add(cat.Subs, cat.Name)
		}
	}
	add(x.Categories, "")
	return caps, nil
}

func (c *Client) Caps(ctx context.Context) (*Caps, error) {
	c.capsOnce.Lock()
	defer c.capsOnce.Unlock()
	if c.caps != nil {
		return c.caps, nil
	}
	body, _, err := c.get(ctx, c.endpoint(url.Values{"t": {"caps"}}))
	if err != nil {
		return nil, err
	}
	caps, err := ParseCaps(body)
	if err != nil {
		return nil, err
	}
	c.caps = caps
	return caps, nil
}

// ---- search ----

type rss struct {
	Channel struct {
		Items []struct {
			Title     string `xml:"title"`
			GUID      string `xml:"guid"`
			Link      string `xml:"link"`
			Comments  string `xml:"comments"`
			PubDate   string `xml:"pubDate"`
			Size      int64  `xml:"size"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
			} `xml:"enclosure"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"item"`
	} `xml:"channel"`
	Error *struct {
		Code        string `xml:"code,attr"`
		Description string `xml:"description,attr"`
	} `xml:"-"`
}

type xmlError struct {
	XMLName     xml.Name `xml:"error"`
	Code        string   `xml:"code,attr"`
	Description string   `xml:"description,attr"`
}

func ParseResults(body []byte, indexer string) ([]Candidate, error) {
	var e xmlError
	if xml.Unmarshal(body, &e) == nil && e.XMLName.Local == "error" {
		if e.Code == "100" || e.Code == "101" || e.Code == "102" {
			return nil, ErrKeyRefused
		}
		return nil, fmt.Errorf("erreur Torznab %s: %s", e.Code, e.Description)
	}
	var r rss
	if err := xml.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("réponse Torznab illisible: %w", err)
	}
	out := make([]Candidate, 0, len(r.Channel.Items))
	for _, it := range r.Channel.Items {
		c := Candidate{Title: strings.TrimSpace(it.Title), GUID: it.GUID, DetailsURL: it.Comments, Size: it.Size, Indexer: indexer, Seeders: -1, Leechers: -1}
		c.DownloadURL = it.Enclosure.URL
		if c.DownloadURL == "" {
			c.DownloadURL = it.Link
		}
		if c.Size == 0 {
			c.Size = it.Enclosure.Length
		}
		if t, err := time.Parse(time.RFC1123Z, it.PubDate); err == nil {
			c.PublishedAt = t
		} else if t, err := time.Parse(time.RFC1123, it.PubDate); err == nil {
			c.PublishedAt = t
		}
		var peers = -1
		for _, a := range it.Attrs {
			switch a.Name {
			case "size":
				if n, err := strconv.ParseInt(a.Value, 10, 64); err == nil && n > 0 {
					c.Size = n
				}
			case "seeders":
				c.Seeders, _ = strconv.Atoi(a.Value)
			case "peers":
				peers, _ = strconv.Atoi(a.Value)
			case "leechers":
				c.Leechers, _ = strconv.Atoi(a.Value)
			case "grabs":
				c.Grabs, _ = strconv.Atoi(a.Value)
			case "infohash":
				c.InfoHash = strings.ToLower(a.Value)
			case "category":
				if n, err := strconv.Atoi(a.Value); err == nil {
					c.Categories = append(c.Categories, n)
				}
			case "downloadvolumefactor":
				c.Freeleech = a.Value == "0"
			case "magneturl":
				if c.DownloadURL == "" {
					c.DownloadURL = a.Value
				}
			}
		}
		if c.Leechers < 0 && peers >= 0 && c.Seeders >= 0 {
			c.Leechers = max(peers-c.Seeders, 0)
		}
		if c.DetailsURL == "" && strings.HasPrefix(it.GUID, "http") {
			c.DetailsURL = it.GUID
		}
		if c.Title != "" && c.DownloadURL != "" {
			out = append(out, c)
		}
	}
	return out, nil
}

func (c *Client) Search(ctx context.Context, q Query) ([]Candidate, error) {
	body, _, err := c.get(ctx, c.endpoint(q.Params()))
	if err != nil {
		return nil, err
	}
	return ParseResults(body, c.cfg.Name)
}

// FetchTorrent downloads a candidate's .torrent, keeping a private copy: a
// tracker's .torrent embeds the passkey and a download may count against the account.
func (c *Client) FetchTorrent(ctx context.Context, cand Candidate) ([]byte, error) {
	path := ""
	if c.cacheDir != "" {
		sum := sha1.Sum([]byte(fmt.Sprintf("%d|%s", c.cfg.ID, cand.Key())))
		path = filepath.Join(c.cacheDir, hex.EncodeToString(sum[:])+".torrent")
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	u := cand.DownloadURL
	if strings.HasPrefix(u, "magnet:") {
		return nil, ErrMagnetOnly
	}
	if !strings.Contains(u, "apikey=") && sameHost(u, c.cfg.URL) {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + url.Values{"apikey": {c.cfg.APIKey}}.Encode()
	}
	body, resp, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Request != nil && resp.Request.URL.Scheme == "magnet" {
		return nil, ErrMagnetOnly
	}
	if len(body) == 0 || body[0] != 'd' {
		return nil, errors.New("le téléchargement n'est pas un fichier .torrent")
	}
	if path != "" {
		_ = os.MkdirAll(c.cacheDir, 0o700)
		tmp := path + ".tmp"
		if os.WriteFile(tmp, body, 0o600) == nil {
			_ = os.Rename(tmp, path)
		}
	}
	return body, nil
}

func sameHost(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && strings.EqualFold(ua.Host, ub.Host)
}

func stripKey(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := parsed.Query()
	q.Del("apikey")
	q.Del("passkey")
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

// SetCaps primes the caps cache (e.g. from the database).
func (c *Client) SetCaps(caps *Caps) {
	c.capsOnce.Lock()
	c.caps = caps
	c.capsOnce.Unlock()
}
