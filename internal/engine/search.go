package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"torrentlinker/internal/match"
	"torrentlinker/internal/meta"
	"torrentlinker/internal/release"
	"torrentlinker/internal/store"
	"torrentlinker/internal/torznab"
)

type IndexerStatus struct {
	ID           int64     `json:"id"`
	Current      string    `json:"current"`
	BlockedUntil time.Time `json:"blocked_until"`
	Queue        int       `json:"queue"`
	Done         int       `json:"done"`
	Errors       int       `json:"errors"`
}

func (e *Engine) IndexerStatuses() map[int64]IndexerStatus {
	q := e.st.SearchQueue(store.Now())
	out := map[int64]IndexerStatus{}
	for _, ix := range e.indexerList() {
		e.mu.RLock()
		cur := ix.current
		e.mu.RUnlock()
		st := q[ix.cfg.ID]
		out[ix.cfg.ID] = IndexerStatus{ID: ix.cfg.ID, Current: cur, BlockedUntil: ix.c.BlockedUntil(), Queue: st.Due, Done: st.Done, Errors: st.Errors}
	}
	return out
}

func (e *Engine) setCurrent(ix *indexerState, s string) {
	e.mu.Lock()
	ix.current = s
	e.mu.Unlock()
}

// searchWorker works through one indexer's due searches, paced by its client.
func (e *Engine) searchWorker(ctx context.Context, ix *indexerState) {
	for ctx.Err() == nil {
		if until := ix.c.BlockedUntil(); time.Until(until) > 0 {
			e.setCurrent(ix, "en pause (limite de requêtes)")
			if !sleep(ctx, time.Until(until)) {
				return
			}
		}
		x, ok := e.st.NextSearch(ix.cfg.ID, store.Now())
		if !ok {
			e.setCurrent(ix, "")
			t := time.NewTimer(5 * time.Minute)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-ix.wake:
				t.Stop()
			case <-t.C:
			}
			continue
		}
		e.runSearch(ctx, ix, x)
	}
}

func (e *Engine) runSearch(ctx context.Context, ix *indexerState, x store.Search) {
	s := e.Settings()
	research := store.Now() + int64(s.ResearchDays)*86400
	item, err := e.st.ItemByID(x.ItemID)
	if err != nil || item.Missing {
		e.st.FinishSearch(x, "skipped", 0, 0, "")
		return
	}
	e.setCurrent(ix, filepath.Base(item.Path))
	defer e.setCurrent(ix, "")
	caps, err := ix.c.Caps(ctx)
	if err == nil && ix.cfg.Caps == "" {
		if b, err := json.Marshal(caps); err == nil {
			e.st.SetIndexerCaps(ix.cfg.ID, string(b))
			ix.cfg.Caps = string(b)
		}
	}
	if err != nil {
		if e.searchFailed(ix, x, err) {
			return
		}
		caps = nil // caps unsupported: plain search
	}
	cats := ix.cfg.Categories[item.Kind]
	if len(cats) == 0 {
		cats = torznab.DefaultCategories(item.Kind, caps)
	}
	var nfos []string
	for rel := range item.Files {
		if strings.HasSuffix(strings.ToLower(rel), ".nfo") {
			nfos = append(nfos, filepath.Join(filepath.Dir(item.Path), filepath.FromSlash(rel)))
		}
	}
	li := item.Library()
	subject := torznab.Subject{Name: filepath.Base(item.Path), SingleFile: li.SingleFile(), Kind: item.Kind,
		IDs: release.FindIDs(filepath.Base(item.Path), nfos), Override: item.QueryOverride}
	queries := torznab.BuildQueries(subject, cats, caps)
	total, matched := 0, 0
	seen := map[string]bool{}
	for qi, q := range queries {
		results, err := ix.c.Search(ctx, q)
		if err != nil {
			if e.searchFailed(ix, x, err) {
				return
			}
			continue
		}
		e.st.IndexerStatus(ix.cfg.ID, "")
		plausible := 0
		for _, cand := range results {
			if seen[cand.Key()] {
				continue
			}
			seen[cand.Key()] = true
			total++
			p, m := e.evaluate(ctx, ix, item, cand)
			if p {
				plausible++
			}
			if m {
				matched++
			}
			if ctx.Err() != nil {
				e.st.FinishSearch(x, "pending", 0, total, "")
				return
			}
		}
		// an id search that found plausible torrents makes the name search redundant
		if plausible > 0 && qi < len(queries)-1 {
			break
		}
	}
	e.st.FinishSearch(x, "done", research, total, "")
	if matched > 0 {
		poke(e.reseedNow)
	}
}

// searchFailed records an indexer error; it returns true when the search must stop.
func (e *Engine) searchFailed(ix *indexerState, x store.Search, err error) bool {
	if errors.Is(err, context.Canceled) {
		e.st.FinishSearch(x, "pending", 0, 0, "")
		return true
	}
	rl, isRateLimited := errors.AsType[*torznab.RateLimited](err)
	switch {
	case isRateLimited:
		e.st.FinishSearch(x, "pending", store.Now()+int64(rl.RetryAfter.Seconds()), 0, "")
		e.warn(fmt.Sprintf("%s: %s", ix.cfg.Name, err), 0)
		return true
	case errors.Is(err, torznab.ErrKeyRefused):
		e.st.IndexerStatus(ix.cfg.ID, err.Error())
		e.st.FinishSearch(x, "error", store.Now()+6*3600, 0, err.Error())
		e.warn(fmt.Sprintf("%s: %s", ix.cfg.Name, err), 0)
		sleep(e.ctx, 10*time.Minute) // don't hammer a refused key
		return true
	}
	e.st.IndexerStatus(ix.cfg.ID, err.Error())
	e.st.FinishSearch(x, "error", store.Now()+3600, 0, err.Error())
	return true
}

// evaluate checks one Candidate; it reports whether it was plausible and matched.
func (e *Engine) evaluate(ctx context.Context, ix *indexerState, item store.Item, cand torznab.Candidate) (plausible, matched bool) {
	s := e.Settings()
	key := cand.Key()
	if _, known := e.st.KnownCandidate(item.ID, ix.cfg.ID, key); known {
		return true, false
	}
	row := &store.Candidate{ItemID: item.ID, IndexerID: ix.cfg.ID, Key: key, Title: cand.Title, Size: cand.Size, Seeders: cand.Seeders,
		DetailsURL: cand.DetailsURL, DownloadURL: cand.DownloadURL, InfoHash: cand.InfoHash}
	if cand.InfoHash != "" {
		if cs := e.hashPresent(cand.InfoHash); cs != nil {
			e.learnFromClient(ix, cs, cand.InfoHash)
			row.Status, row.Reason = store.CandPresent, "déjà dans "+cs.cfg.Name
			e.st.SaveCandidate(row)
			return true, false
		}
	}
	upper := s.SizeTolerance
	if s.SearchPartial {
		upper = 1/s.MinPartialCoverage - 1 + s.SizeTolerance
	}
	if cand.Size > 0 && (float64(cand.Size) < float64(item.Size)*(1-s.SizeTolerance) || float64(cand.Size) > float64(item.Size)*(1+upper)) {
		return false, false
	}
	data, err := ix.c.FetchTorrent(ctx, cand)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return true, false
		}
		row.Status, row.Reason = store.CandFailed, "téléchargement du .torrent: "+err.Error()
		e.st.SaveCandidate(row)
		return true, false
	}
	m, err := meta.Parse(data)
	if err != nil {
		row.Status, row.Reason = store.CandFailed, ".torrent illisible: "+err.Error()
		e.st.SaveCandidate(row)
		return true, false
	}
	row.InfoHash = m.InfoHash
	if e.st.LearnTrackerHosts(ix.cfg.ID, m.TrackerHosts()) {
		e.info(fmt.Sprintf("%s: tracker identifié (%s)", ix.cfg.Name, strings.Join(m.TrackerHosts(), ", ")), 0)
		poke(e.refreshNow)
	}
	if cs := e.hashPresent(m.InfoHash); cs != nil {
		row.Status, row.Reason = store.CandPresent, "déjà dans "+cs.cfg.Name
		e.st.SaveCandidate(row)
		return true, false
	}
	r, ok := match.Match(item.Files, m.FileSizes(), s.rules())
	row.Coverage = r.Coverage
	if !ok {
		row.Status = store.CandNoMatch
		row.Reason = fmt.Sprintf("%d/%d fichiers de même taille (%.0f%%)", len(r.Pairs), len(r.Pairs)+len(r.Absent), r.Coverage*100)
		e.st.SaveCandidate(row)
		return true, false
	}
	row.Match = &r
	if err := e.keepTorrent(m.InfoHash, data); err != nil {
		row.Status, row.Reason = store.CandFailed, "stockage du .torrent: "+err.Error()
		e.st.SaveCandidate(row)
		return true, false
	}
	name := filepath.Base(item.Path)
	if r.Full() {
		row.Status = store.CandReview
		if s.AutoInject {
			row.Status = store.CandQueued
		}
		if s.LocalVerify != "none" {
			bad, err := e.localVerify(item, m, r, true)
			switch {
			case err != nil:
				// never inject blind: the client's check runs on a resumed torrent
				row.Status, row.Reason = store.CandReview, "données illisibles ici, vérification locale impossible: à valider manuellement"
			case bad >= 0:
				row.Status, row.Reason = store.CandRejected, fmt.Sprintf("vérification locale: la pièce %d diffère", bad)
				e.st.SaveCandidate(row)
				e.warn(fmt.Sprintf("Rejeté: %s ↔ %s (%s)", name, cand.Title, row.Reason), item.ID)
				return true, false
			}
		}
	} else {
		row.Status = store.CandReview
		row.Reason = fmt.Sprintf("correspondance partielle: %d fichier(s) absent(s)", len(r.Absent))
		if s.AutoInjectPartial {
			row.Status = store.CandQueued
		}
	}
	if err := e.st.SaveCandidate(row); err != nil {
		e.warn("Enregistrement du candidat: "+err.Error(), item.ID)
		return true, false
	}
	verb := "à valider"
	if row.Status == store.CandQueued {
		verb = "en file d'injection"
	}
	e.good(fmt.Sprintf("Correspondance %s sur %s: %s ↔ %s (%s)", map[bool]string{true: "complète", false: "partielle"}[r.Full()], ix.cfg.Name, name, cand.Title, verb), item.ID)
	return true, true
}

// learnFromClient: a torrent found by infohash in a client tells which tracker the indexer serves.
func (e *Engine) learnFromClient(ix *indexerState, cs *clientState, hash string) {
	if ct, ok := e.st.TorrentCache(cs.cfg.ID)[strings.ToLower(hash)]; ok && len(ct.Trackers) > 0 {
		if e.st.LearnTrackerHosts(ix.cfg.ID, ct.Trackers) {
			e.info(fmt.Sprintf("%s: tracker identifié (%s)", ix.cfg.Name, strings.Join(ct.Trackers, ", ")), 0)
			poke(e.refreshNow)
		}
	}
}

// localVerify hashes pieces of the match from local data. With spot, only a
// few pieces are read; it returns the first bad piece or -1. An error means
// the data could not be read (it is then left to the client's check).
func (e *Engine) localVerify(item store.Item, m *meta.Torrent, r match.Result, spot bool) (int, error) {
	save := filepath.Dir(item.Path)
	present := map[string]bool{}
	for t := range r.Pairs {
		present[t] = true
	}
	within := m.PiecesWithin(present)
	if len(within) == 0 {
		return -1, nil
	}
	pieces := within
	if spot {
		pieces = meta.SpotPieces(within, 6)
	}
	resolve := func(tp string) string {
		if l, ok := r.Pairs[tp]; ok {
			return filepath.Join(save, filepath.FromSlash(l))
		}
		return ""
	}
	for _, l := range r.Pairs {
		if _, err := os.Stat(filepath.Join(save, filepath.FromSlash(l))); err != nil {
			return -1, err
		}
	}
	return m.VerifyPieces(pieces, resolve, e.ctx.Done())
}
