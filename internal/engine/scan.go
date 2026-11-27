package engine

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"torrentlinker/internal/client"
	"torrentlinker/internal/library"
	"torrentlinker/internal/match"
	"torrentlinker/internal/release"
	"torrentlinker/internal/store"
)

func (e *Engine) scanLoop() {
	// first scan shortly after start, once clients had a chance to answer
	if !sleep(e.ctx, 3*time.Second) {
		return
	}
	for {
		e.scanAll()
		wait := time.Duration(e.Settings().ScanIntervalMin) * time.Minute
		t := time.NewTimer(wait)
		select {
		case <-e.ctx.Done():
			t.Stop()
			return
		case <-e.scanNow:
			t.Stop()
		case <-t.C:
		}
	}
}

type ScanStatus struct {
	Scanning     bool      `json:"scanning"`
	LastScan     time.Time `json:"last_scan"`
	LastCoverage time.Time `json:"last_coverage"`
}

func (e *Engine) ScanStatus() ScanStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return ScanStatus{e.scanning, e.lastScan, e.lastCover}
}

func (e *Engine) setScanning(v bool) {
	e.mu.Lock()
	e.scanning = v
	if !v {
		e.lastScan = time.Now()
	}
	e.mu.Unlock()
}

func (e *Engine) scanAll() {
	folders, err := e.st.Folders()
	if err != nil {
		e.warn("Lecture des dossiers impossible: "+err.Error(), 0)
		return
	}
	e.setScanning(true)
	defer e.setScanning(false)
	roots := e.seededRoots()
	cache := e.st.ScanCache()
	total, changed := 0, 0
	for _, f := range folders {
		if !f.Enabled || e.ctx.Err() != nil {
			continue
		}
		start := store.Now()
		res := library.Scan(f.Folder, cache, roots)
		msg := ""
		if len(res.Errors) > 0 {
			msg = fmt.Sprintf("%d chemin(s) illisible(s), ex: %s: %s", len(res.Errors), res.Errors[0].Path, res.Errors[0].Message)
			e.warn("Dossier "+f.Path+": "+msg, 0)
		}
		if _, err := os.Stat(f.Path); err != nil {
			// an unmounted share must not mark the whole library missing
			e.st.FolderScanned(f.ID, "dossier inaccessible: "+err.Error())
			continue
		}
		for _, it := range res.Items {
			_, ch, err := e.st.UpsertItem(store.Item{FolderID: f.ID, Source: "library", Path: it.Path, Within: it.Within, Kind: string(f.Kind),
				Files: it.Files, Size: it.Size(), Signature: it.Signature})
			if err != nil {
				e.warn("Enregistrement de "+it.Path+": "+err.Error(), 0)
				continue
			}
			total++
			if ch {
				changed++
			}
		}
		if len(res.Errors) == 0 {
			e.st.MarkMissing(f.ID, "library", start)
		}
		e.st.FolderScanned(f.ID, msg)
	}
	e.info(fmt.Sprintf("Scan terminé: %d éléments, %d nouveaux ou modifiés", total, changed), 0)
	e.computeCoverage()
}

// seededRoots: where each client torrent starts on disk (local view).
func (e *Engine) seededRoots() map[string]bool {
	out := map[string]bool{}
	for _, cs := range e.clientList() {
		for _, ct := range e.st.TorrentCache(cs.cfg.ID) {
			save := cs.cfg.Mappings.ToLocal(ct.SavePath)
			for rel := range ct.Files {
				first, _, _ := strings.Cut(rel, "/")
				out[filepath.Join(save, first)] = true
			}
		}
	}
	return out
}

func (e *Engine) clientLoop() {
	for {
		e.refreshClients()
		e.computeCoverage()
		t := time.NewTimer(time.Duration(e.Settings().ClientRefreshSec) * time.Second)
		select {
		case <-e.ctx.Done():
			t.Stop()
			return
		case <-e.refreshNow:
			t.Stop()
		case <-t.C:
		}
	}
}

// refreshClients reads every client's torrents; files and trackers of new
// torrents are fetched once and cached.
func (e *Engine) refreshClients() {
	for _, cs := range e.clientList() {
		if cs.c == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
		err := e.refreshClient(ctx, cs)
		cancel()
		msg := ""
		if err != nil {
			msg = err.Error()
			if cs.err != msg {
				e.warn(fmt.Sprintf("Client %s: %s", cs.cfg.Name, msg), 0)
			}
		}
		cs.mu.Lock()
		cs.err = msg
		version := cs.cfg.Version
		cs.mu.Unlock()
		e.st.ClientStatus(cs.cfg.ID, version, msg)
	}
}

func (e *Engine) refreshClient(ctx context.Context, cs *clientState) error {
	cs.mu.Lock()
	known := cs.cfg.Version
	cs.mu.Unlock()
	if known == "" {
		v, err := cs.c.Version(ctx)
		if err != nil {
			return err
		}
		cs.mu.Lock()
		cs.cfg.Version = v
		cs.mu.Unlock()
	}
	list, err := cs.c.Torrents(ctx)
	if err != nil {
		cs.mu.Lock()
		cs.cfg.Version = ""
		cs.mu.Unlock()
		return err
	}
	for i := range list {
		list[i].Client, list[i].ClientID = cs.cfg.Name, cs.cfg.ID
	}
	cache := e.st.TorrentCache(cs.cfg.ID)
	keep := map[string]bool{}
	var missing []client.Torrent
	for _, t := range list {
		keep[t.Hash] = true
		if c, ok := cache[t.Hash]; !ok || c.SavePath != t.SavePath {
			missing = append(missing, t)
		}
	}
	// fetch details of new torrents, a few at a time
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, t := range missing {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(t client.Torrent) {
			defer wg.Done()
			defer func() { <-sem }()
			files, err := cs.c.Files(ctx, t.Hash)
			if err != nil || len(files) == 0 {
				return // metadata not there yet (magnet) or transient: next round
			}
			trackers, _ := cs.c.Trackers(ctx, t.Hash)
			m := make(map[string]int64, len(files))
			for _, f := range files {
				m[f.Path] = f.Size
			}
			e.st.CacheTorrent(cs.cfg.ID, t.Hash, store.CachedTorrent{Files: m, Trackers: trackers, SavePath: t.SavePath})
		}(t)
	}
	wg.Wait()
	e.st.ForgetTorrents(cs.cfg.ID, keep)
	cs.mu.Lock()
	cs.torrents = list
	cs.refreshed = time.Now()
	cs.mu.Unlock()
	return nil
}

// computeCoverage classifies every item per indexer and queues searches.
func (e *Engine) computeCoverage() {
	e.coverMu.Lock()
	defer e.coverMu.Unlock()
	s := e.Settings()
	ignore := match.IgnoreList(s.Ignore)
	indexers, _ := e.st.Indexers()
	hostIndexers := map[string][]int64{}
	var enabled []int64
	for _, ix := range indexers {
		for _, h := range ix.TrackerHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			hostIndexers[h] = append(hostIndexers[h], ix.ID)
		}
		if ix.Enabled {
			enabled = append(enabled, ix.ID)
		}
	}
	// local file path -> indexers whose torrents hold it ("0" = any torrent)
	files := map[string]map[int64]bool{}
	roots := map[string]map[int64]bool{} // where each torrent starts on disk
	var completeTorrents []clientTorrent
	present := map[string]bool{}
	allRead := true // every client answered: absence of a torrent is meaningful
	for _, cs := range e.clientList() {
		cs.mu.Lock()
		torrents := cs.torrents
		if cs.err != "" || cs.refreshed.IsZero() {
			allRead = false
		}
		cs.mu.Unlock()
		states := map[string]client.Torrent{}
		for _, t := range torrents {
			states[t.Hash] = t
			present[t.Hash] = true
		}
		for hash, ct := range e.st.TorrentCache(cs.cfg.ID) {
			ids := map[int64]bool{0: true}
			for _, h := range ct.Trackers {
				for _, id := range hostIndexers[strings.ToLower(h)] {
					ids[id] = true
				}
			}
			save := cs.cfg.Mappings.ToLocal(ct.SavePath)
			for rel := range ct.Files {
				first, _, _ := strings.Cut(rel, "/")
				root := filepath.Join(save, first)
				if roots[root] == nil {
					roots[root] = map[int64]bool{}
				}
				for id := range ids {
					roots[root][id] = true
				}
				p := filepath.Join(save, filepath.FromSlash(rel))
				if files[p] == nil {
					files[p] = map[int64]bool{}
				}
				for id := range ids {
					files[p][id] = true
				}
			}
			if t, ok := states[hash]; ok && t.Progress >= 1 {
				completeTorrents = append(completeTorrents, clientTorrent{cs, t, ct})
			}
		}
	}
	if s.CrossSeedFromClient {
		e.syncClientItems(completeTorrents)
	}
	// Reseeds made through link folders cover their item on their indexer.
	reseeded := map[int64]map[int64]bool{}
	if cands, err := e.st.Candidates(`c.status IN ('seeding','verified_partial','verifying')`); err == nil {
		for _, c := range cands {
			if !present[c.InfoHash] && allRead && c.Status != store.CandVerifying {
				e.st.SetCandidateStatus(c.ID, store.CandRemoved, "n'est plus dans le client")
				e.info("Torrent retiré du client, élément de nouveau à partager: "+c.Title, c.ItemID)
				continue
			}
			if present[c.InfoHash] {
				if reseeded[c.ItemID] == nil {
					reseeded[c.ItemID] = map[int64]bool{}
				}
				reseeded[c.ItemID][c.IndexerID] = true
			}
		}
	}
	items, err := e.st.AllItems(true)
	if err != nil {
		e.warn("Couverture: "+err.Error(), 0)
		return
	}
	tx, err := e.st.DB.Begin()
	if err != nil {
		return
	}
	ensure, _ := tx.Prepare(`INSERT INTO searches(item_id,indexer_id,state,next_at) VALUES(?,?,'pending',0) ON CONFLICT DO NOTHING`)
	update, _ := tx.Prepare(`UPDATE items SET state=?, covered=? WHERE id=?`)
	for _, it := range items {
		content := []string{}
		for rel := range it.Files {
			if !ignore.Matches(rel) {
				content = append(content, rel)
			}
		}
		if len(content) == 0 {
			for rel := range it.Files {
				content = append(content, rel)
			}
		}
		save := filepath.Dir(it.Path)
		count := map[int64]int{}
		anyIndexer := 0
		for _, rel := range content {
			ids := files[filepath.Join(save, filepath.FromSlash(rel))]
			if it.Within != "" {
				// an episode of a pack is seeded only by torrents of its own:
				// the pack's torrent does not stop it being cross-seeded alone
				ids = roots[it.Path]
			}
			for id := range ids {
				count[id]++
			}
			for id := range ids {
				if id != 0 {
					anyIndexer++
					break
				}
			}
		}
		covered := []int64{}
		for id, n := range count {
			if id != 0 && n == len(content) {
				covered = append(covered, id)
			}
		}
		for id := range reseeded[it.ID] {
			if !contains(covered, id) {
				covered = append(covered, id)
			}
		}
		state := "orphan"
		switch {
		case len(covered) > 0:
			state = "seeded"
		case anyIndexer > 0:
			state = "partial"
		}
		// without cross-seed, data seeded anywhere is left alone
		if !s.CrossSeed && count[0] == len(content) {
			covered = append(covered[:0], enabled...)
			if state == "orphan" {
				state = "seeded"
			}
		}
		slices.Sort(covered)
		if state != it.State || fmt.Sprint(covered) != fmt.Sprint(it.Covered) {
			update.Exec(state, jsonInts(covered), it.ID)
		}
		if state != "partial" {
			for _, ix := range enabled {
				if !contains(covered, ix) {
					ensure.Exec(it.ID, ix)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		e.warn("Couverture: "+err.Error(), 0)
	}
	e.mu.Lock()
	e.lastCover = time.Now()
	e.mu.Unlock()
	for _, ix := range e.indexerList() {
		poke(ix.wake)
	}
}

type clientTorrent struct {
	cs *clientState
	t  client.Torrent
	ct store.CachedTorrent
}

// syncClientItems turns complete client torrents whose data is not a library
// item into items of their own, so their data can be cross-seeded.
func (e *Engine) syncClientItems(list []clientTorrent) {
	start := store.Now()
	linkDir := e.Settings().LinkDir
	folders, _ := e.st.Folders()
	inLibrary := func(p string) bool {
		for _, f := range folders {
			if p == f.Path || strings.HasPrefix(p, filepath.Clean(f.Path)+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	for _, x := range list {
		save := x.cs.cfg.Mappings.ToLocal(x.ct.SavePath)
		if linkDir != "" && strings.HasPrefix(save, filepath.Clean(linkDir)+string(filepath.Separator)) {
			continue // our own link layouts
		}
		roots := map[string]bool{}
		for rel := range x.ct.Files {
			first, _, _ := strings.Cut(rel, "/")
			roots[first] = true
		}
		if len(roots) != 1 {
			continue
		}
		var root string
		for r := range roots {
			root = r
		}
		p := filepath.Join(save, root)
		if inLibrary(p) {
			continue // library items already stand for this data
		}
		var size int64
		for _, s := range x.ct.Files {
			size += s
		}
		kind := guessKind(root, x.t.Category)
		e.st.UpsertItem(store.Item{Source: "client", Path: p, Kind: kind, Files: x.ct.Files, Size: size, Signature: "torrent:" + x.t.Hash})
	}
	e.st.MarkMissing(0, "client", start)
}

func guessKind(name, category string) string {
	c := strings.ToLower(category)
	switch {
	case strings.Contains(c, "tv") || strings.Contains(c, "serie") || strings.Contains(c, "sonarr"):
		return "series"
	case strings.Contains(c, "movie") || strings.Contains(c, "film") || strings.Contains(c, "radarr"):
		return "movie"
	case strings.Contains(c, "music") || strings.Contains(c, "musique") || strings.Contains(c, "lidarr"):
		return "music"
	case strings.Contains(c, "book") || strings.Contains(c, "livre") || strings.Contains(c, "readarr"):
		return "ebook"
	}
	in := release.Parse(release.StripExt(name))
	switch {
	case in.Season > 0 || in.Episode > 0 || in.Pack:
		return "series"
	case in.Year > 0 && (release.IsVideo(name) || path.Ext(name) == ""):
		return "movie"
	}
	return "other"
}

func contains(list []int64, x int64) bool {
	return slices.Contains(list, x)
}

func jsonInts(list []int64) string {
	parts := make([]string, len(list))
	for i, v := range list {
		parts[i] = fmt.Sprint(v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}
