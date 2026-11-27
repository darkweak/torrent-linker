package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"torrentlinker/internal/client"
	"torrentlinker/internal/match"
	"torrentlinker/internal/meta"
	"torrentlinker/internal/store"
)

func (e *Engine) reseedLoop() {
	for {
		queued, _ := e.st.Candidates(`c.status=? ORDER BY c.id`, store.CandQueued)
		for _, c := range queued {
			if e.ctx.Err() != nil {
				return
			}
			e.reseed(c)
		}
		t := time.NewTimer(time.Minute)
		select {
		case <-e.ctx.Done():
			t.Stop()
			return
		case <-e.reseedNow:
			t.Stop()
		case <-t.C:
		}
	}
}

type reseedError struct {
	reject bool
	msg    string
}

func (r reseedError) Error() string { return r.msg }

func fail(msg string, args ...any) error   { return reseedError{false, fmt.Sprintf(msg, args...)} }
func reject(msg string, args ...any) error { return reseedError{true, fmt.Sprintf(msg, args...)} }

func (e *Engine) reseed(c store.Candidate) {
	item, err := e.st.ItemByID(c.ItemID)
	if err != nil {
		e.st.SetCandidateStatus(c.ID, store.CandFailed, "élément introuvable")
		return
	}
	cs := e.reseedClient()
	if cs == nil || cs.c == nil {
		e.st.SetCandidateStatus(c.ID, store.CandReview, "aucun client torrent configuré")
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Minute)
	defer cancel()
	cs.mu.Lock()
	err = e.setUpReseed(ctx, cs, item, c)
	cs.mu.Unlock()
	name := filepath.Base(item.Path)
	if err != nil {
		status := store.CandFailed
		if re, ok := errors.AsType[reseedError](err); ok && re.reject {
			status = store.CandRejected
		}
		if errors.Is(err, client.ErrAlreadyPresent) {
			status = store.CandPresent
		}
		e.st.SetCandidateStatus(c.ID, status, err.Error())
		e.warn(fmt.Sprintf("Reseed impossible pour %s ↔ %s: %s", name, c.Title, err), item.ID)
		return
	}
	e.info(fmt.Sprintf("Ajouté à %s, vérification en cours: %s", cs.cfg.Name, c.Title), item.ID)
	poke(e.refreshNow)
}

func (e *Engine) setUpReseed(ctx context.Context, cs *clientState, item store.Item, c store.Candidate) error {
	s := e.Settings()
	data, err := os.ReadFile(e.torrentPath(c.InfoHash))
	if err != nil {
		return fail(".torrent introuvable, relancez la recherche")
	}
	m, err := meta.Parse(data)
	if err != nil {
		return fail(".torrent illisible: %v", err)
	}
	if c.Match == nil {
		return fail("correspondance absente")
	}
	r := *c.Match
	if x, _ := cs.c.Torrent(ctx, m.InfoHash); x != nil {
		return client.ErrAlreadyPresent
	}
	save := filepath.Dir(item.Path)
	readable := true
	for t, l := range r.Pairs {
		st, err := os.Stat(filepath.Join(save, filepath.FromSlash(l)))
		if err != nil {
			if os.IsNotExist(err) && item.Source == "library" {
				return fail("fichier local disparu: %s", l)
			}
			readable = false
			break
		}
		if st.Size() != m.FileSizes()[t] {
			return fail("fichier local modifié: %s", l)
		}
	}
	partial := !r.Full()
	// with skipped files (absent or ignored), pieces they share with present files
	// can never complete: verify the pieces lying entirely in present files
	needsPieces := len(r.Unwanted()) > 0
	required := []int(nil)
	expected := 1.0
	if needsPieces {
		present := map[string]bool{}
		for t := range r.Pairs {
			present[t] = true
		}
		required = m.PiecesWithin(present)
		if len(required) == 0 {
			return reject("aucune pièce vérifiable avec les fichiers présents")
		}
		// libtorrent counts whole pieces: wanted = pieces touching a wanted file
		unwanted := map[string]bool{}
		for _, p := range r.Unwanted() {
			unwanted[p] = true
		}
		skipped := map[int]bool{}
		for _, p := range m.PiecesWithin(unwanted) {
			skipped[p] = true
		}
		pieceSize := func(p int) int64 { return min(m.PieceLength, m.TotalSize()-int64(p)*m.PieceLength) }
		var reqBytes, wanted int64
		for _, p := range required {
			reqBytes += pieceSize(p)
		}
		for p := range m.Pieces {
			if !skipped[p] {
				wanted += pieceSize(p)
			}
		}
		expected = min(float64(reqBytes)/float64(wanted), 1)
	}
	if readable && (partial || s.LocalVerify == "full") {
		bad, err := e.localVerify(item, m, r, false)
		if err != nil {
			return fail("lecture locale: %v", err)
		}
		if bad >= 0 {
			return reject("vérification locale: la pièce %d diffère", bad)
		}
	} else if partial && !readable {
		return fail("données illisibles localement: une correspondance partielle doit être vérifiée avant l'ajout")
	}
	// layout: torrent paths as they are, renamed in the client, or a link folder
	renames := r.Renames()
	layout := cs.cfg.Layout
	if layout == "" || layout == "auto" {
		layout = "rename"
		if !cs.c.CanRename() || (partial && s.LinkDir != "") {
			layout = "symlink"
		}
	}
	if layout == "rename" && !cs.c.CanRename() {
		layout = "symlink"
	}
	if len(renames) == 0 && !(partial && layout != "rename") {
		layout = "direct"
	}
	tags := append(append([]string{}, s.Tags...), tagName(c.IndexerName))
	opt := client.AddOptions{Paused: true, Tags: tags, Category: cs.cfg.Category}
	linkDir := ""
	switch layout {
	case "direct", "rename":
		opt.SavePath = cs.cfg.Mappings.ToClient(save)
		if layout == "rename" {
			for old := range renames {
				if _, err := os.Lstat(filepath.Join(save, filepath.FromSlash(old))); err == nil {
					return fail("le renommage déplacerait un fichier existant: %s (utilisez un dossier de liens)", old)
				}
			}
		}
	case "symlink", "hardlink":
		if s.LinkDir == "" {
			return fail("ce torrent a d'autres noms de fichiers: configurez un dossier de liens dans les réglages")
		}
		linkDir = filepath.Join(s.LinkDir, m.InfoHash)
		if err := makeLinks(linkDir, save, r, cs.cfg.Mappings, layout == "hardlink"); err != nil {
			os.RemoveAll(linkDir)
			return fail("dossier de liens: %v", err)
		}
		opt.SavePath = cs.cfg.Mappings.ToClient(linkDir)
	default:
		return fail("disposition inconnue: %s", layout)
	}
	h := m.InfoHash
	cleanup := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cs.c.Remove(rctx, h)
		if linkDir != "" {
			os.RemoveAll(linkDir)
		}
	}
	if err := cs.c.Add(ctx, data, opt); err != nil {
		if linkDir != "" {
			os.RemoveAll(linkDir)
		}
		return err
	}
	e.st.SetCandidateClient(c.ID, cs.cfg.ID)
	// wait until the client has settled the new torrent (paused, not checking)
	if err := waitFor(ctx, 45*time.Second, func() (bool, error) {
		x, err := cs.c.Torrent(ctx, h)
		return x != nil && (x.State == client.StatePaused || x.State == client.StateMissing || x.State == client.StateError), err
	}); err != nil {
		cleanup()
		return fail("le client n'a pas pris en compte le torrent: %v", err)
	}
	files, err := cs.c.Files(ctx, h)
	if err != nil {
		cleanup()
		return fail("liste des fichiers: %v", err)
	}
	if layout == "rename" {
		for _, step := range renamePlan(renames, m.FileSizes()) {
			if err := cs.c.Rename(ctx, h, step[0], step[1]); err != nil {
				cleanup()
				return fail("renommage dans le client: %v", err)
			}
		}
		if client.RenamesVisible(cs.c) {
			want := map[string]bool{}
			for _, l := range r.Pairs {
				want[l] = true
			}
			if err := waitFor(ctx, 45*time.Second, func() (bool, error) {
				f, err := cs.c.Files(ctx, h)
				n := 0
				for _, x := range f {
					if want[x.Path] {
						n++
					}
				}
				return n == len(want), err
			}); err != nil {
				cleanup()
				return fail("le client n'a pas appliqué les renommages: %v", err)
			}
		}
	}
	unwanted := map[string]bool{}
	for _, p := range r.Unwanted() {
		unwanted[p] = true
	}
	var skip []int
	if len(unwanted) > 0 {
		// file order and indexes follow the torrent; renamed paths no longer match by name
		for i, f := range m.Files {
			if unwanted[f.Path] {
				skip = append(skip, indexOf(files, i))
			}
		}
		if err := cs.c.SkipFiles(ctx, h, skip); err != nil {
			cleanup()
			return fail("exclusion des fichiers absents: %v", err)
		}
	}
	if err := cs.c.Recheck(ctx, h); err != nil {
		cleanup()
		return fail("vérification: %v", err)
	}
	if err := e.st.AddReseed(store.Reseed{Hash: h, ClientID: cs.cfg.ID, CandidateID: c.ID, Partial: needsPieces, Required: required,
		Expected: expected, LinkDir: linkDir, RecheckedAt: store.Now()}); err != nil {
		cleanup()
		return fail("enregistrement: %v", err)
	}
	e.st.SetCandidateStatus(c.ID, store.CandVerifying, layoutLabel(layout))
	return nil
}

func layoutLabel(l string) string {
	return map[string]string{"direct": "mêmes chemins", "rename": "renommé dans le client", "symlink": "liens symboliques", "hardlink": "liens physiques"}[l]
}

// indexOf maps a torrent file index to the client's file index (they match for
// every supported client; the lookup guards against reordered listings).
func indexOf(files []client.File, i int) int {
	for _, f := range files {
		if f.Index == i {
			return f.Index
		}
	}
	return i
}

func tagName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer(",", " ", " ", "-").Replace(s)
}

// renamePlan orders renames so a swap of names never overwrites: when a target
// is also a torrent path, everything goes through temporary names first.
func renamePlan(renames map[string]string, torrentPaths map[string]int64) [][2]string {
	olds := make([]string, 0, len(renames))
	clash := false
	for old, nw := range renames {
		olds = append(olds, old)
		if _, ok := torrentPaths[nw]; ok {
			clash = true
		}
	}
	sort.Strings(olds)
	var out [][2]string
	if !clash {
		for _, old := range olds {
			out = append(out, [2]string{old, renames[old]})
		}
		return out
	}
	for _, old := range olds {
		out = append(out, [2]string{old, old + ".tl-tmp"})
	}
	for _, old := range olds {
		out = append(out, [2]string{old + ".tl-tmp", renames[old]})
	}
	return out
}

// makeLinks lays the torrent's paths out in dir, each pointing to the local file.
// Symlink targets use the client's path namespace so the client can follow them.
func makeLinks(dir, save string, r match.Result, maps client.Mapper, hard bool) error {
	for t, l := range r.Pairs {
		dst := filepath.Join(dir, filepath.FromSlash(t))
		if !strings.HasPrefix(dst, filepath.Clean(dir)+string(filepath.Separator)) {
			return fmt.Errorf("chemin hors du dossier: %s", t)
		}
		src := filepath.Join(save, filepath.FromSlash(l))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		os.Remove(dst)
		var err error
		if hard {
			err = os.Link(src, dst)
		} else {
			err = os.Symlink(maps.ToClient(src), dst)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func waitFor(ctx context.Context, timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		ok, err := cond()
		if ok {
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	if last != nil {
		return last
	}
	return errors.New("délai dépassé")
}

// ---- verification ----

func (e *Engine) verifyLoop() {
	for {
		e.checkVerifications()
		if !sleep(e.ctx, 4*time.Second) {
			return
		}
	}
}

const (
	recheckGrace   = 15 * time.Second // a recheck may take a moment to show as checking
	verifyDeadline = 24 * time.Hour
)

func (e *Engine) checkVerifications() {
	list, err := e.st.Reseeds()
	if err != nil || len(list) == 0 {
		return
	}
	for _, r := range list {
		cs := e.clientByID(r.ClientID)
		if cs == nil || cs.c == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
		e.checkOne(ctx, cs, r)
		cancel()
	}
}

func (e *Engine) checkOne(ctx context.Context, cs *clientState, r store.Reseed) {
	cand, err := e.st.CandidateByID(r.CandidateID)
	if err != nil {
		e.st.EndReseed(r.Hash)
		return
	}
	t, err := cs.c.Torrent(ctx, r.Hash)
	if err != nil {
		return // client unreachable: try again later
	}
	if t == nil {
		e.st.SetCandidateStatus(cand.ID, store.CandRemoved, "retiré du client pendant la vérification")
		e.st.EndReseed(r.Hash)
		if r.LinkDir != "" {
			os.RemoveAll(r.LinkDir)
		}
		return
	}
	if t.State == client.StateChecking || t.State == client.StateQueued {
		if !r.SawChecking {
			e.st.SawChecking(r.Hash)
		}
		return
	}
	elapsed := time.Since(time.Unix(r.RecheckedAt, 0))
	if elapsed > verifyDeadline {
		e.st.SetCandidateStatus(cand.ID, store.CandFailed, "vérification trop longue, torrent laissé en pause")
		e.st.EndReseed(r.Hash)
		return
	}
	ok := false
	if !r.Partial {
		ok = t.Progress >= 0.99999
	} else {
		pieces, err := cs.c.Pieces(ctx, r.Hash)
		if err != nil {
			return
		}
		if pieces != nil {
			ok = len(r.Required) > 0
			for _, p := range r.Required {
				if p >= len(pieces) || !pieces[p] {
					ok = false
					break
				}
			}
		} else {
			ok = t.Progress+0.002 >= r.Expected
		}
	}
	if !ok && !r.SawChecking && elapsed < recheckGrace {
		return // the check has not started yet
	}
	name := cand.Title
	if ok {
		if cand.Match != nil && !cand.Match.Full() {
			e.st.SetCandidateStatus(cand.ID, store.CandPartialOK, "pièces présentes vérifiées; laissé en pause (fichiers manquants)")
			e.good(fmt.Sprintf("Vérifié (partiel), laissé en pause: %s", name), cand.ItemID)
		} else {
			if err := cs.c.Start(ctx, r.Hash); err != nil {
				return // retry on next pass
			}
			e.st.SetCandidateStatus(cand.ID, store.CandSeeding, cand.Reason)
			e.good(fmt.Sprintf("Vérifié à 100%%, en partage: %s", name), cand.ItemID)
		}
		e.st.EndReseed(r.Hash)
		poke(e.refreshNow)
		return
	}
	// a failed check: remove the torrent (never the data) and remember the rejection
	if err := cs.c.Remove(ctx, r.Hash); err != nil {
		return
	}
	if r.LinkDir != "" {
		os.RemoveAll(r.LinkDir)
	}
	e.st.ForgetTorrent(cs.cfg.ID, r.Hash)
	e.st.SetCandidateStatus(cand.ID, store.CandRejected, fmt.Sprintf("vérification du client échouée (%.1f%%)", t.Progress*100))
	e.st.EndReseed(r.Hash)
	e.warn(fmt.Sprintf("Vérification échouée, torrent retiré (données intactes): %s", name), cand.ItemID)
}

// ---- user decisions ----

func (e *Engine) Accept(id int64) error {
	c, err := e.st.CandidateByID(id)
	if err != nil {
		return err
	}
	switch c.Status {
	case store.CandReview, store.CandFailed, store.CandRejected, store.CandRemoved:
	default:
		return fmt.Errorf("statut %q: rien à faire", c.Status)
	}
	if c.Match == nil {
		return errors.New("ce candidat n'a pas de correspondance de fichiers")
	}
	e.st.SetCandidateStatus(id, store.CandQueued, "validé")
	poke(e.reseedNow)
	return nil
}

func (e *Engine) Reject(id int64) error {
	c, err := e.st.CandidateByID(id)
	if err != nil {
		return err
	}
	if c.Status == store.CandVerifying || c.Status == store.CandSeeding {
		return errors.New("déjà dans le client: retirez-le du client d'abord")
	}
	e.st.SetCandidateStatus(id, store.CandRejected, "rejeté manuellement")
	return nil
}

// StartPartial starts a verified partial reseed (missing files stay skipped).
func (e *Engine) StartPartial(id int64) error {
	c, err := e.st.CandidateByID(id)
	if err != nil {
		return err
	}
	if c.Status != store.CandPartialOK {
		return errors.New("ce torrent n'est pas une correspondance partielle vérifiée")
	}
	cs := e.clientByID(c.ClientID)
	if cs == nil {
		return errors.New("client introuvable")
	}
	if err := cs.c.Start(e.ctx, c.InfoHash); err != nil {
		return err
	}
	e.st.SetCandidateStatus(id, store.CandSeeding, "partiel, démarré manuellement")
	return nil
}
