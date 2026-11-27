package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"torrentlinker/internal/match"
	"torrentlinker/internal/meta"
	"torrentlinker/internal/store"
	"torrentlinker/internal/torznab"
	"torrentlinker/internal/upload"
)

// UploadSettings drive the creation of new C411 uploads for items no torrent matches.
type UploadSettings struct {
	Enabled     bool   `json:"enabled"`
	IndexerID   int64  `json:"indexer_id"` // the C411 indexer (where "not found" is decided)
	APIBase     string `json:"api_base"`   // https://c411.org
	Team        string `json:"team"`       // default team tag ("" → the name's own, else NOTAG)
	AutoPrepare bool   `json:"auto_prepare"`
	AutoSend    bool   `json:"auto_send"` // send drafts without review when nothing blocks them
}

// UploadSecrets never leave the server.
type UploadSecrets struct {
	Announce string `json:"announce"` // private announce URL (holds the passkey)
	APIKey   string `json:"apikey"`   // C411 key with drafts:rw ("" → the indexer's key)
	TMDbKey  string `json:"tmdb_key"`
}

func defaultUploadSettings() UploadSettings {
	return UploadSettings{APIBase: "https://c411.org", AutoPrepare: true}
}

func (e *Engine) UploadSettings() (UploadSettings, UploadSecrets) {
	set := defaultUploadSettings()
	e.st.Get("upload", &set)
	var sec UploadSecrets
	e.st.Get("upload.secrets", &sec)
	return set, sec
}

func (e *Engine) SaveUploadSettings(set UploadSettings, sec UploadSecrets) error {
	if set.APIBase == "" {
		set.APIBase = "https://c411.org"
	}
	if u, err := url.Parse(set.APIBase); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("adresse de l'API C411 invalide")
	}
	if sec.Announce != "" {
		if u, err := url.Parse(sec.Announce); err != nil || u.Host == "" || !strings.HasPrefix(u.Scheme, "http") {
			return errors.New("adresse d'annonce invalide (https://…/announce/…)")
		}
	}
	if set.Enabled && set.IndexerID == 0 {
		return errors.New("choisissez l'indexeur C411")
	}
	if err := e.st.Set("upload", set); err != nil {
		return err
	}
	if err := e.st.Set("upload.secrets", sec); err != nil {
		return err
	}
	poke(e.uploadNow)
	return nil
}

func (e *Engine) c411() (*upload.C411, error) {
	set, sec := e.UploadSettings()
	key := sec.APIKey
	if key == "" && set.IndexerID != 0 {
		if ix, err := e.st.IndexerByID(set.IndexerID); err == nil {
			key = ix.APIKey
		}
	}
	if key == "" {
		return nil, errors.New("aucune clé API C411 configurée")
	}
	c := upload.NewC411(set.APIBase, key)
	if e.c411HTTP != nil {
		c.HTTP = e.c411HTTP
	}
	return c, nil
}

// ---- progress of sends ----

type progress struct {
	mu sync.Mutex
	m  map[int64]float64
}

func (p *progress) set(id int64, v float64) {
	p.mu.Lock()
	p.m[id] = v
	p.mu.Unlock()
}

func (p *progress) get(id int64) (float64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.m[id]
	return v, ok
}

func (p *progress) done(id int64) {
	p.mu.Lock()
	delete(p.m, id)
	p.mu.Unlock()
}

func (e *Engine) SendProgress(id int64) (float64, bool) { return e.sending.get(id) }

// ---- preparation ----

type PrepareRequest struct {
	Category int     `json:"category"`
	Sub      int     `json:"sub"`
	Name     string  `json:"name"`
	Team     *string `json:"team"`
}

// PrepareUpload (re)builds the upload of an item: name, files, NFO, description, rules.
func (e *Engine) PrepareUpload(ctx context.Context, itemID int64, req PrepareRequest) (*store.Upload, error) {
	item, err := e.st.ItemByID(itemID)
	if err != nil {
		return nil, err
	}
	set, sec := e.UploadSettings()
	old, oldErr := e.st.UploadByItem(itemID)
	if oldErr == nil && (old.Status == store.UpSent || old.Status == store.UpSending) {
		return nil, errors.New("cet upload a déjà été envoyé")
	}
	cat := req.Category
	if cat == 0 && oldErr == nil {
		cat = old.Category
	}
	if cat == 0 {
		cat = upload.DefaultCategory(item.Kind)
	}
	if cat == 0 {
		return nil, errors.New("choisissez la catégorie C411 de cet élément")
	}
	team := set.Team
	if oldErr == nil {
		team = old.Team
	}
	if req.Team != nil {
		team = strings.TrimSpace(*req.Team)
	}
	in := upload.Input{ItemPath: item.Path, Files: item.Files, Category: cat, Sub: req.Sub, Team: team, Title: req.Name,
		Ignore: match.IgnoreList(e.Settings().Ignore), TMDb: upload.NewTMDb(sec.TMDbKey)}
	if oldErr == nil && old.Category == cat {
		in.Facts = old.Facts
	}
	p, err := upload.Prepare(ctx, in)
	if err != nil {
		return nil, err
	}
	u := store.Upload{ItemID: itemID, Category: p.Category, Sub: p.Sub, Name: p.Name, Suggested: p.Suggested, Team: team,
		Files: p.Files, NFO: p.NFO, Description: p.Description, Refusals: p.Refusals, Warnings: p.Warnings, Hints: p.Hints,
		Extra: p.Extra, Facts: p.Facts, TMDb: p.TMDb, Signature: item.Signature, Size: p.Size, Query: p.Query, Options: map[int][]int{}}
	if oldErr == nil {
		u.ID = old.ID
		if old.Category == cat && old.Sub == p.Sub {
			u.Options = old.Options
		}
	}
	// C411's options for the subcategory, pre-filled from what the files say
	if c, err := e.c411(); err == nil {
		if types, err := c.Options(ctx, p.Sub); err == nil {
			if len(u.Options) == 0 {
				u.Options = upload.SuggestOptions(types, p.Hints)
			}
		}
	}
	u.Existing = e.existingReleases(ctx, set, p)
	u.Status = statusOf(&u)
	if err := e.st.SaveUpload(&u); err != nil {
		return nil, err
	}
	return &u, nil
}

func statusOf(u *store.Upload) string {
	switch {
	case len(u.Refusals) > 0:
		return store.UpBlocked
	case len(u.Existing) > 0:
		return store.UpExisting
	}
	return store.UpReady
}

// existingReleases asks the tracker what it already has of this title.
func (e *Engine) existingReleases(ctx context.Context, set UploadSettings, p *upload.Prepared) []upload.Existing {
	out := []upload.Existing{}
	seen := map[string]bool{}
	if p.TMDb != nil {
		if c, err := e.c411(); err == nil {
			if list, err := c.ByTMDb(ctx, p.TMDb.ID, p.TMDb.Type); err == nil {
				for _, x := range list {
					if !seen[x.Title] {
						seen[x.Title] = true
						out = append(out, x)
					}
				}
			}
		}
	}
	ix := e.indexerByID(set.IndexerID)
	if ix == nil || strings.TrimSpace(p.Query) == "" {
		return out
	}
	cat, _ := upload.CategoryByID(p.Category)
	q := torznab.Query{Mode: torznab.ModeSearch, Q: p.Query, Limit: 25}
	if cat.Root != 0 {
		q.Categories = []int{cat.Root}
	}
	sctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	res, err := ix.c.Search(sctx, q)
	if err != nil {
		return out
	}
	for _, r := range res {
		if seen[r.Title] {
			continue
		}
		seen[r.Title] = true
		out = append(out, upload.Existing{Title: r.Title, Size: r.Size, Seeders: r.Seeders, InfoHash: r.InfoHash, URL: r.DetailsURL})
		if len(out) >= 15 {
			break
		}
	}
	return out
}

// UpdateUpload saves the user's edits. A new name, category, subcategory or
// team rebuilds the files, NFO and description.
type UploadPatch struct {
	Name        *string       `json:"name"`
	Category    *int          `json:"category"`
	Sub         *int          `json:"sub"`
	Team        *string       `json:"team"`
	Options     map[int][]int `json:"options"`
	NFO         *string       `json:"nfo"`
	Description *string       `json:"description"`
}

func (e *Engine) UpdateUpload(ctx context.Context, id int64, p UploadPatch) (*store.Upload, error) {
	u, err := e.st.UploadByID(id)
	if err != nil {
		return nil, err
	}
	if u.Status == store.UpSent || u.Status == store.UpSending {
		return nil, errors.New("cet upload a déjà été envoyé")
	}
	rebuild := (p.Name != nil && *p.Name != u.Name) || (p.Category != nil && *p.Category != u.Category) ||
		(p.Sub != nil && *p.Sub != u.Sub) || (p.Team != nil && *p.Team != u.Team)
	if rebuild {
		req := PrepareRequest{Category: u.Category, Sub: u.Sub, Team: p.Team}
		if p.Category != nil {
			req.Category, req.Sub = *p.Category, 0
		}
		if p.Sub != nil {
			req.Sub = *p.Sub
		}
		if p.Name != nil && *p.Name != u.Suggested {
			req.Name = *p.Name
		} else if p.Name == nil && u.Name != u.Suggested && p.Team == nil {
			req.Name = u.Name
		}
		nu, err := e.PrepareUpload(ctx, u.ItemID, req)
		if err != nil {
			return nil, err
		}
		if p.Options != nil && nu.Category == u.Category && nu.Sub == u.Sub {
			nu.Options = p.Options
			e.st.SaveUpload(nu)
		}
		return nu, nil
	}
	if p.Options != nil {
		u.Options = p.Options
	}
	if p.NFO != nil {
		u.NFO = *p.NFO
	}
	if p.Description != nil {
		u.Description = *p.Description
	}
	if u.Status != store.UpDismissed {
		u.Status = statusOf(&u)
	}
	if err := e.st.SaveUpload(&u); err != nil {
		return nil, err
	}
	return &u, nil
}

// UploadOptions lists C411's options of the upload's subcategory.
func (e *Engine) UploadOptions(ctx context.Context, id int64) ([]upload.OptionType, error) {
	u, err := e.st.UploadByID(id)
	if err != nil {
		return nil, err
	}
	c, err := e.c411()
	if err != nil {
		return nil, err
	}
	return c.Options(ctx, u.Sub)
}

func (e *Engine) DismissUpload(id int64, dismiss bool) error {
	u, err := e.st.UploadByID(id)
	if err != nil {
		return err
	}
	if u.Status == store.UpSent || u.Status == store.UpSending {
		return errors.New("déjà envoyé")
	}
	if dismiss {
		e.st.SetUploadStatus(id, store.UpDismissed, "")
	} else {
		e.st.SetUploadStatus(id, statusOf(&u), "")
	}
	return nil
}

// ---- sending ----

// SendUpload makes the torrent, saves the C411 draft, then seeds the torrent
// from the local files. It runs in the background.
func (e *Engine) SendUpload(id int64) error {
	u, err := e.st.UploadByID(id)
	if err != nil {
		return err
	}
	if err := e.checkSendable(context.Background(), &u); err != nil {
		return err
	}
	e.st.SetUploadStatus(id, store.UpSending, "")
	e.sending.set(id, 0)
	e.wg.Go(func() {
		defer e.sending.done(id)
		if err := e.send(u); err != nil {
			e.st.SetUploadStatus(id, store.UpFailed, err.Error())
			e.warn(fmt.Sprintf("Upload C411 échoué pour %s : %s", u.Name, err), u.ItemID)
		}
	})
	return nil
}

func (e *Engine) checkSendable(ctx context.Context, u *store.Upload) error {
	set, sec := e.UploadSettings()
	switch {
	case u.Status == store.UpSent || u.Status == store.UpSending:
		return errors.New("déjà envoyé")
	case len(u.Refusals) > 0:
		return errors.New("une règle C411 bloque cet upload : " + u.Refusals[0].Text)
	case sec.Announce == "":
		return errors.New("renseignez votre adresse d'annonce C411 dans les réglages")
	case set.IndexerID == 0:
		return errors.New("choisissez l'indexeur C411 dans les réglages")
	}
	c, err := e.c411()
	if err != nil {
		return err
	}
	types, err := c.Options(ctx, u.Sub)
	if err != nil {
		return fmt.Errorf("options de la catégorie: %w", err)
	}
	if missing := upload.MissingOptions(types, u.Options); len(missing) > 0 {
		return errors.New(missing[0].Text)
	}
	return nil
}

func (e *Engine) send(u store.Upload) error {
	ctx := e.ctx
	_, sec := e.UploadSettings()
	set, _ := e.UploadSettings()
	item, err := e.st.ItemByID(u.ItemID)
	if err != nil {
		return err
	}
	save := filepath.Dir(item.Path)
	var files []meta.NewFile
	for _, f := range u.Files {
		local := filepath.Join(save, filepath.FromSlash(f.LocalPath))
		st, err := os.Stat(local)
		if err != nil {
			return fmt.Errorf("fichier introuvable: %s", f.LocalPath)
		}
		if st.Size() != f.Size {
			return fmt.Errorf("fichier modifié depuis la préparation: %s (régénérez l'upload)", f.LocalPath)
		}
		files = append(files, meta.NewFile{TorrentPath: f.TorrentPath, Local: local, Size: f.Size})
	}
	e.info("Création du torrent pour C411 : "+u.Name, u.ItemID)
	data, err := meta.Create(files, []string{sec.Announce}, "C411", func(done, total int64) {
		e.sending.set(u.ID, float64(done)/float64(total))
	}, ctx.Done())
	if err != nil {
		return err
	}
	m, err := meta.Parse(data)
	if err != nil {
		return err
	}
	dir := filepath.Join(e.dataDir, "uploads", fmt.Sprint(u.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	base := strings.NewReplacer("/", "_", "\\", "_").Replace(u.Name)
	os.WriteFile(filepath.Join(dir, base+".torrent"), data, 0o600)
	os.WriteFile(filepath.Join(dir, base+".nfo"), []byte(u.NFO), 0o600)
	c, err := e.c411()
	if err != nil {
		return err
	}
	types, err := c.Options(ctx, u.Sub)
	if err != nil {
		return err
	}
	body := upload.DraftBody(u.Name, u.Description, u.Category, u.Sub, data, u.NFO, upload.OptionsBody(types, u.Options), u.Extra)
	draft, err := c.SaveDraft(ctx, body)
	if err != nil {
		return err
	}
	e.st.UploadSent(u.ID, draft, m.InfoHash)
	e.good(fmt.Sprintf("Brouillon C411 n°%d créé : %s — à relire et publier sur C411", draft, u.Name), u.ItemID)
	// seed it from the local files, as a reseed (C411 refuses an uploader who does not seed)
	if err := e.keepTorrent(m.InfoHash, data); err != nil {
		return err
	}
	r := match.Result{Pairs: upload.Pairs(u.Files), Coverage: 1}
	cand := &store.Candidate{ItemID: u.ItemID, IndexerID: set.IndexerID, Key: "upload:" + m.InfoHash, Title: u.Name, Size: m.TotalSize(),
		Seeders: 0, InfoHash: m.InfoHash, Status: store.CandQueued, Coverage: 1, Match: &r, Reason: fmt.Sprintf("upload C411 (brouillon n°%d)", draft)}
	if err := e.st.SaveCandidate(cand); err != nil {
		return err
	}
	poke(e.reseedNow)
	return nil
}

// ---- background preparation ----

func (e *Engine) uploadLoop() {
	if !sleep(e.ctx, 20*time.Second) {
		return
	}
	for {
		e.uploadRound()
		t := time.NewTimer(10 * time.Minute)
		select {
		case <-e.ctx.Done():
			t.Stop()
			return
		case <-e.uploadNow:
			t.Stop()
		case <-t.C:
		}
	}
}

func (e *Engine) uploadRound() {
	set, _ := e.UploadSettings()
	if !set.Enabled || set.IndexerID == 0 {
		return
	}
	if set.AutoPrepare {
		items, err := e.st.UploadCandidates(set.IndexerID, 25)
		if err == nil {
			for _, it := range items {
				if e.ctx.Err() != nil {
					return
				}
				if upload.DefaultCategory(it.Kind) == 0 {
					continue // the user picks the category of "other" folders
				}
				u, err := e.PrepareUpload(e.ctx, it.ID, PrepareRequest{})
				if err != nil {
					e.warn(fmt.Sprintf("Préparation de l'upload de %s : %s", filepath.Base(it.Path), err), it.ID)
					continue
				}
				e.info(fmt.Sprintf("Upload C411 préparé (%s) : %s", uploadStatusLabel(u.Status), u.Name), it.ID)
			}
		}
	}
	if set.AutoSend {
		ready, _ := e.st.Uploads(`u.status=? ORDER BY u.id LIMIT 5`, store.UpReady)
		for _, u := range ready {
			if e.ctx.Err() != nil {
				return
			}
			if err := e.SendUpload(u.ID); err != nil {
				e.st.SetUploadStatus(u.ID, u.Status, err.Error())
				continue
			}
			// one at a time: hashing is heavy and C411 rate-limits
			for {
				if _, busy := e.sending.get(u.ID); !busy || !sleep(e.ctx, 2*time.Second) {
					break
				}
			}
		}
	}
}

func uploadStatusLabel(s string) string {
	return map[string]string{store.UpReady: "prêt", store.UpExisting: "releases similaires à vérifier", store.UpBlocked: "bloqué par une règle"}[s]
}

func (e *Engine) PrepareUploadsNow() { poke(e.uploadNow) }
