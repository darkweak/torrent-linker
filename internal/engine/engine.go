// Package engine runs TorrentLinker's work in the background, independent of
// any browser: library scans, client refreshes and coverage, per-indexer
// searches, reseeds and their verification.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"torrentlinker/internal/client"
	"torrentlinker/internal/match"
	"torrentlinker/internal/store"
	"torrentlinker/internal/torznab"
)

type Settings struct {
	ScanIntervalMin     int      `json:"scan_interval_min"`
	ClientRefreshSec    int      `json:"client_refresh_sec"`
	ResearchDays        int      `json:"research_days"`
	SizeTolerance       float64  `json:"size_tolerance"`
	MinPartialCoverage  float64  `json:"min_partial_coverage"`
	SearchPartial       bool     `json:"search_partial"`
	AutoInject          bool     `json:"auto_inject"`
	AutoInjectPartial   bool     `json:"auto_inject_partial"`
	LocalVerify         string   `json:"local_verify"` // none | spot | full
	ReseedClientID      int64    `json:"reseed_client_id"`
	LinkDir             string   `json:"link_dir"`
	CrossSeed           bool     `json:"cross_seed"`
	CrossSeedFromClient bool     `json:"cross_seed_from_client"`
	Ignore              []string `json:"ignore"`
	Tags                []string `json:"tags"`
	DownloadDir         string   `json:"download_dir"`
}

func DefaultSettings() Settings {
	return Settings{
		ScanIntervalMin: 360, ClientRefreshSec: 120, ResearchDays: 14, SizeTolerance: 0.02, MinPartialCoverage: 0.5,
		AutoInject: true, LocalVerify: "spot", CrossSeed: true, CrossSeedFromClient: true,
		Ignore: append([]string{}, match.DefaultIgnore...), Tags: []string{"torrentlinker"},
	}
}

func (s Settings) rules() match.Rules {
	return match.Rules{SizeTolerance: s.SizeTolerance, MinPartialCoverage: s.MinPartialCoverage, Ignore: match.IgnoreList(s.Ignore)}
}

type clientState struct {
	cfg       store.Client
	c         client.Client
	mu        sync.Mutex // serialises reseed set-ups on this client
	torrents  []client.Torrent
	refreshed time.Time
	err       string
}

type indexerState struct {
	cfg     store.Indexer
	c       *torznab.Client
	wake    chan struct{}
	cancel  context.CancelFunc
	current string
}

type Engine struct {
	st      *store.Store
	dataDir string
	log     *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.RWMutex
	settings Settings
	clients  map[int64]*clientState
	indexers map[int64]*indexerState

	scanNow     chan struct{}
	refreshNow  chan struct{}
	reseedNow   chan struct{}
	scanning    bool
	lastScan    time.Time
	lastCover   time.Time
	coverMu     sync.Mutex
	searchCache *resultCache
	uploadNow   chan struct{}
	sending     *progress
	c411HTTP    *http.Client // tests point the C411 API elsewhere
}

func New(st *store.Store, dataDir string, log *slog.Logger) *Engine {
	return &Engine{st: st, dataDir: dataDir, log: log, clients: map[int64]*clientState{}, indexers: map[int64]*indexerState{},
		scanNow: make(chan struct{}, 1), refreshNow: make(chan struct{}, 1), reseedNow: make(chan struct{}, 1), searchCache: newResultCache(),
		uploadNow: make(chan struct{}, 1), sending: &progress{m: map[int64]float64{}}}
}

func (e *Engine) Settings() Settings {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.settings
}

func (e *Engine) SaveSettings(s Settings) error {
	if s.SizeTolerance < 0 || s.SizeTolerance > 0.5 || s.MinPartialCoverage <= 0 || s.MinPartialCoverage > 1 {
		return errors.New("tolérance ou couverture hors limites")
	}
	if s.ScanIntervalMin < 5 {
		s.ScanIntervalMin = 5
	}
	if s.ClientRefreshSec < 15 {
		s.ClientRefreshSec = 15
	}
	if s.ResearchDays < 1 {
		s.ResearchDays = 1
	}
	if s.LocalVerify != "none" && s.LocalVerify != "full" {
		s.LocalVerify = "spot"
	}
	if err := e.st.Set("engine", s); err != nil {
		return err
	}
	e.mu.Lock()
	e.settings = s
	e.mu.Unlock()
	e.Refresh()
	return nil
}

// Start loads configuration and launches the background loops.
func (e *Engine) Start(ctx context.Context) {
	e.ctx, e.cancel = context.WithCancel(ctx)
	s := DefaultSettings()
	e.st.Get("engine", &s)
	e.settings = s
	e.st.ResetStuckSearches()
	e.st.ResetSendingUploads()
	e.Reload()
	e.loop("scan", e.scanLoop)
	e.loop("clients", e.clientLoop)
	e.loop("reseed", e.reseedLoop)
	e.loop("verify", e.verifyLoop)
	e.loop("housekeeping", e.housekeeping)
	e.loop("uploads", e.uploadLoop)
	e.st.Log("info", "Moteur démarré", 0)
}

func (e *Engine) Stop() {
	if e.cancel != nil {
		e.cancel()
	}
	e.wg.Wait()
}

func (e *Engine) loop(name string, fn func()) {
	e.wg.Go(func() {
		for {
			func() {
				defer func() {
					if r := recover(); r != nil {
						e.log.Error("loop panic", "loop", name, "panic", r)
						e.st.Log("error", fmt.Sprintf("Erreur interne (%s): %v", name, r), 0)
					}
				}()
				fn()
			}()
			if e.ctx.Err() != nil {
				return
			}
			sleep(e.ctx, 5*time.Second) // restart a crashed loop
		}
	})
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (e *Engine) Scan()    { poke(e.scanNow) }
func (e *Engine) Refresh() { poke(e.refreshNow) }

// Reload rebuilds clients and indexer workers from the database.
func (e *Engine) Reload() {
	clients, _ := e.st.Clients()
	indexers, _ := e.st.Indexers()
	e.mu.Lock()
	defer e.mu.Unlock()
	nextClients := map[int64]*clientState{}
	for _, cfg := range clients {
		if !cfg.Enabled {
			continue
		}
		old := e.clients[cfg.ID]
		if old != nil && fmt.Sprint(old.cfg) == fmt.Sprint(cfg) {
			nextClients[cfg.ID] = old
			continue
		}
		c, err := client.New(cfg.Config)
		cs := &clientState{cfg: cfg, c: c}
		if err != nil {
			cs.err = err.Error()
		}
		nextClients[cfg.ID] = cs
	}
	e.clients = nextClients
	for id, ix := range e.indexers {
		ix.cancel()
		delete(e.indexers, id)
	}
	cacheDir := filepath.Join(e.dataDir, "cache", "torrents")
	for _, cfg := range indexers {
		if !cfg.Enabled {
			continue
		}
		ctx, cancel := context.WithCancel(e.ctx)
		ix := &indexerState{cfg: cfg, wake: make(chan struct{}, 1), cancel: cancel,
			c: torznab.New(torznab.Config{ID: cfg.ID, Name: cfg.Name, URL: cfg.URL, APIKey: cfg.APIKey,
				MinInterval: time.Duration(cfg.MinInterval * float64(time.Second)), HourlyLimit: cfg.HourlyLimit}, cacheDir, nil)}
		if cfg.Caps != "" {
			var caps torznab.Caps
			if json.Unmarshal([]byte(cfg.Caps), &caps) == nil {
				ix.c.SetCaps(&caps)
			}
		}
		e.indexers[cfg.ID] = ix
		e.wg.Go(func() {
			e.searchWorker(ctx, ix)
		})
	}
	poke(e.refreshNow)
}

func (e *Engine) clientList() []*clientState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]*clientState, 0, len(e.clients))
	for _, c := range e.clients {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].cfg.ID < out[j].cfg.ID })
	return out
}

func (e *Engine) indexerList() []*indexerState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]*indexerState, 0, len(e.indexers))
	for _, x := range e.indexers {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].cfg.ID < out[j].cfg.ID })
	return out
}

func (e *Engine) clientByID(id int64) *clientState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.clients[id]
}

func (e *Engine) indexerByID(id int64) *indexerState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.indexers[id]
}

// reseedClient is where Reseeds go: the configured one, else the first enabled.
func (e *Engine) reseedClient() *clientState {
	s := e.Settings()
	if s.ReseedClientID != 0 {
		if c := e.clientByID(s.ReseedClientID); c != nil {
			return c
		}
	}
	list := e.clientList()
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// hashPresent tells which client already has a torrent.
func (e *Engine) hashPresent(hash string) *clientState {
	hash = strings.ToLower(hash)
	for _, cs := range e.clientList() {
		cs.mu.Lock()
		list := cs.torrents
		cs.mu.Unlock()
		for _, t := range list {
			if t.Hash == hash {
				return cs
			}
		}
	}
	return nil
}

func (e *Engine) info(msg string, itemID int64) {
	e.log.Info(msg)
	e.st.Log("info", msg, itemID)
}

func (e *Engine) warn(msg string, itemID int64) {
	e.log.Warn(msg)
	e.st.Log("warn", msg, itemID)
}

func (e *Engine) good(msg string, itemID int64) {
	e.log.Info(msg)
	e.st.Log("success", msg, itemID)
}

func (e *Engine) housekeeping() {
	for {
		e.st.PurgeSessions()
		e.st.TrimActivity(5000)
		e.searchCache.purge()
		if !sleep(e.ctx, time.Hour) {
			return
		}
	}
}

// torrentPath is where the app keeps its own copy of a candidate's .torrent.
func (e *Engine) torrentPath(hash string) string {
	return filepath.Join(e.dataDir, "torrents", hash+".torrent")
}

func (e *Engine) keepTorrent(hash string, data []byte) error {
	p := e.torrentPath(hash)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}
