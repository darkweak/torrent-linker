package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"torrentlinker/internal/client"
	"torrentlinker/internal/meta"
	"torrentlinker/internal/store"
	"torrentlinker/internal/torznab"
)

// resultCache keeps manual search results so the browser never sees download URLs.
type resultCache struct {
	mu sync.Mutex
	m  map[string]cachedResult
}

type cachedResult struct {
	indexerID int64
	cand      torznab.Candidate
	at        time.Time
}

func newResultCache() *resultCache { return &resultCache{m: map[string]cachedResult{}} }

func (c *resultCache) put(ix int64, cand torznab.Candidate) string {
	b := make([]byte, 12)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	c.mu.Lock()
	c.m[tok] = cachedResult{ix, cand, time.Now()}
	c.mu.Unlock()
	return tok
}

func (c *resultCache) get(tok string) (cachedResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[tok]
	return r, ok
}

func (c *resultCache) purge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.m {
		if time.Since(v.at) > 6*time.Hour {
			delete(c.m, k)
		}
	}
}

type SearchResult struct {
	torznab.Candidate
	Token     string `json:"token"`
	IndexerID int64  `json:"indexer_id"`
	InClient  string `json:"in_client,omitempty"`
}

type SearchResponse struct {
	Results []SearchResult    `json:"results"`
	Errors  map[string]string `json:"errors"`
}

// ManualSearch queries the chosen indexers in parallel.
func (e *Engine) ManualSearch(ctx context.Context, q string, mode string, indexerIDs []int64, cats []int) SearchResponse {
	resp := SearchResponse{Results: []SearchResult{}, Errors: map[string]string{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ix := range e.indexerList() {
		if len(indexerIDs) > 0 && !contains(indexerIDs, ix.cfg.ID) {
			continue
		}
		wg.Add(1)
		go func(ix *indexerState) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			query := torznab.Query{Mode: torznab.Mode(mode), Q: q, Categories: cats, Limit: 100}
			if query.Mode == "" {
				query.Mode = torznab.ModeSearch
			}
			res, err := ix.c.Search(ctx, query)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				resp.Errors[ix.cfg.Name] = err.Error()
				return
			}
			for _, c := range res {
				r := SearchResult{Candidate: c, Token: e.searchCache.put(ix.cfg.ID, c), IndexerID: ix.cfg.ID}
				if c.InfoHash != "" {
					if cs := e.hashPresent(c.InfoHash); cs != nil {
						r.InClient = cs.cfg.Name
					}
				}
				resp.Results = append(resp.Results, r)
			}
		}(ix)
	}
	wg.Wait()
	sort.SliceStable(resp.Results, func(i, j int) bool { return resp.Results[i].Seeders > resp.Results[j].Seeders })
	return resp
}

type GrabRequest struct {
	Token    string `json:"token"`
	ClientID int64  `json:"client_id"`
	SavePath string `json:"save_path"` // local view; empty: settings or client default
	Category string `json:"category"`
	Paused   bool   `json:"paused"`
}

// Grab downloads a search result's .torrent and adds it to a client.
func (e *Engine) Grab(ctx context.Context, g GrabRequest) (string, error) {
	r, ok := e.searchCache.get(g.Token)
	if !ok {
		return "", errors.New("résultat expiré: relancez la recherche")
	}
	ix := e.indexerByID(r.indexerID)
	if ix == nil {
		return "", errors.New("indexeur indisponible")
	}
	cs := e.clientByID(g.ClientID)
	if cs == nil {
		cs = e.reseedClient()
	}
	if cs == nil || cs.c == nil {
		return "", errors.New("aucun client torrent")
	}
	data, err := ix.c.FetchTorrent(ctx, r.cand)
	if err != nil {
		return "", err
	}
	m, err := meta.Parse(data)
	if err != nil {
		return "", err
	}
	save := g.SavePath
	if save == "" {
		save = e.Settings().DownloadDir
	}
	opt := client.AddOptions{Paused: g.Paused, Category: g.Category, Tags: append(append([]string{}, e.Settings().Tags...), tagName(ix.cfg.Name))}
	if opt.Category == "" {
		opt.Category = cs.cfg.Category
	}
	if save != "" {
		opt.SavePath = cs.cfg.Mappings.ToClient(save)
	}
	if err := cs.c.Add(ctx, data, opt); err != nil {
		return "", err
	}
	e.st.LearnTrackerHosts(ix.cfg.ID, m.TrackerHosts())
	e.info(fmt.Sprintf("Envoyé à %s: %s", cs.cfg.Name, r.cand.Title), 0)
	poke(e.refreshNow)
	return m.InfoHash, nil
}

// ---- torrents overview ----

type ClientStatus struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Version   string    `json:"version"`
	Error     string    `json:"error"`
	Torrents  int       `json:"torrents"`
	Refreshed time.Time `json:"refreshed"`
	UpSpeed   int64     `json:"up_speed"`
	DlSpeed   int64     `json:"dl_speed"`
}

func (e *Engine) ClientStatuses() []ClientStatus {
	out := []ClientStatus{}
	for _, cs := range e.clientList() {
		cs.mu.Lock()
		st := ClientStatus{ID: cs.cfg.ID, Name: cs.cfg.Name, Kind: cs.cfg.Kind, Version: cs.cfg.Version, Error: cs.err, Torrents: len(cs.torrents), Refreshed: cs.refreshed}
		for _, t := range cs.torrents {
			st.UpSpeed += t.UpSpeed
			st.DlSpeed += t.DlSpeed
		}
		cs.mu.Unlock()
		out = append(out, st)
	}
	return out
}

// Torrents lists every client's torrents, with the indexer each belongs to.
func (e *Engine) Torrents() []TorrentRow {
	indexers, _ := e.Indexers()
	hostName := map[string]string{}
	for _, ix := range indexers {
		for _, h := range ix.TrackerHosts {
			hostName[strings.ToLower(h)] = ix.Name
		}
	}
	out := []TorrentRow{}
	for _, cs := range e.clientList() {
		cache := e.st.TorrentCache(cs.cfg.ID)
		cs.mu.Lock()
		for _, t := range cs.torrents {
			row := TorrentRow{Torrent: t}
			tracker := t.Tracker
			if ct, ok := cache[t.Hash]; ok && len(ct.Trackers) > 0 {
				tracker = ct.Trackers[0]
			}
			row.TrackerHost = tracker
			row.Indexer = hostName[strings.ToLower(tracker)]
			out = append(out, row)
		}
		cs.mu.Unlock()
	}
	return out
}

type TorrentRow struct {
	client.Torrent
	TrackerHost string `json:"tracker_host"`
	Indexer     string `json:"indexer"`
}

func (e *Engine) TorrentAction(ctx context.Context, clientID int64, hash, action string) error {
	cs := e.clientByID(clientID)
	if cs == nil || cs.c == nil {
		return errors.New("client introuvable")
	}
	var err error
	switch action {
	case "start":
		err = cs.c.Start(ctx, hash)
	case "stop":
		err = cs.c.Stop(ctx, hash)
	case "recheck":
		err = cs.c.Recheck(ctx, hash)
	case "remove":
		err = cs.c.Remove(ctx, hash) // never deletes data
	default:
		return fmt.Errorf("action inconnue: %s", action)
	}
	if err == nil {
		poke(e.refreshNow)
	}
	return err
}

// Indexers returns stored indexers (helper for the API layer).
func (e *Engine) Indexers() ([]storeIndexer, error) { return e.st.Indexers() }

type storeIndexer = store.Indexer
