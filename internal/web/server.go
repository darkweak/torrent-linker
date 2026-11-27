// Package web serves the HTTP API and the embedded web UI.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"torrentlinker/internal/client"
	"torrentlinker/internal/engine"
	"torrentlinker/internal/library"
	"torrentlinker/internal/store"
	"torrentlinker/internal/torznab"
	"torrentlinker/internal/upload"
)

//go:embed static
var static embed.FS

type Config struct {
	PasswordHash string // from the environment, hashed at start; empty: stored password
	NoAuth       bool   // authentication handled by a reverse proxy
	SecureCookie bool
	RootPath     string
	Version      string
}

type Server struct {
	cfg   Config
	st    *store.Store
	eng   *engine.Engine
	log   *slog.Logger
	limit *limiter
}

func New(cfg Config, st *store.Store, eng *engine.Engine, log *slog.Logger) *Server {
	cfg.RootPath = strings.TrimRight(cfg.RootPath, "/")
	return &Server{cfg: cfg, st: st, eng: eng, log: log, limit: &limiter{hits: map[string][]time.Time{}}}
}

const secretMask = "••••••••"

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/setup", s.setup)

	api := func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error)) {
		mux.Handle(pattern, s.authed(func(w http.ResponseWriter, r *http.Request) {
			v, err := h(w, r)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, store.ErrNotFound) {
					code = http.StatusNotFound
				}
				writeJSON(w, code, map[string]string{"error": err.Error()})
				return
			}
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			writeJSON(w, http.StatusOK, v)
		}))
	}
	api("GET /api/dashboard", s.dashboard)
	api("GET /api/activity", s.activity)
	api("GET /api/settings", func(w http.ResponseWriter, r *http.Request) (any, error) { return s.eng.Settings(), nil })
	api("PUT /api/settings", s.putSettings)
	api("POST /api/password", s.changePassword)

	api("GET /api/clients", s.listClients)
	api("POST /api/clients", s.saveClient)
	api("PUT /api/clients/{id}", s.saveClient)
	api("DELETE /api/clients/{id}", s.deleteClient)
	api("POST /api/clients/test", s.testClient)

	api("GET /api/indexers", s.listIndexers)
	api("POST /api/indexers", s.saveIndexer)
	api("PUT /api/indexers/{id}", s.saveIndexer)
	api("DELETE /api/indexers/{id}", s.deleteIndexer)
	api("POST /api/indexers/test", s.testIndexer)
	api("POST /api/indexers/import", s.importIndexers)

	api("GET /api/folders", func(w http.ResponseWriter, r *http.Request) (any, error) { return s.st.Folders() })
	api("POST /api/folders", s.saveFolder)
	api("PUT /api/folders/{id}", s.saveFolder)
	api("DELETE /api/folders/{id}", s.deleteFolder)
	api("POST /api/scan", func(w http.ResponseWriter, r *http.Request) (any, error) { s.eng.Scan(); return nil, nil })
	api("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) (any, error) { s.eng.Refresh(); return nil, nil })
	api("GET /api/fs", s.browse)

	api("GET /api/items", s.listItems)
	api("GET /api/items/{id}", s.getItem)
	api("POST /api/items/{id}/search", s.searchItem)

	api("GET /api/candidates", s.listCandidates)
	api("POST /api/candidates/{id}/{action}", s.candidateAction)

	api("GET /api/torrents", func(w http.ResponseWriter, r *http.Request) (any, error) { return s.eng.Torrents(), nil })
	api("POST /api/torrents/action", s.torrentAction)
	api("GET /api/upload/settings", s.getUploadSettings)
	api("PUT /api/upload/settings", s.putUploadSettings)
	api("GET /api/upload/categories", func(w http.ResponseWriter, r *http.Request) (any, error) { return upload.Categories, nil })
	api("GET /api/uploads", s.listUploads)
	api("GET /api/uploads/{id}", s.getUpload)
	api("PUT /api/uploads/{id}", s.putUpload)
	api("GET /api/uploads/{id}/options", s.uploadOptions)
	api("POST /api/uploads/{id}/{action}", s.uploadAction)
	api("POST /api/items/{id}/upload", s.prepareUpload)
	api("POST /api/uploads/prepare", func(w http.ResponseWriter, r *http.Request) (any, error) { s.eng.PrepareUploadsNow(); return nil, nil })
	api("GET /api/search", s.manualSearch)
	api("POST /api/grab", s.grab)

	sub, _ := fs.Sub(static, "static")
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		files.ServeHTTP(w, r)
	})

	var h http.Handler = s.secure(mux)
	if s.cfg.RootPath != "" {
		root := s.cfg.RootPath
		outer := http.NewServeMux()
		outer.Handle(root+"/", http.StripPrefix(root, h))
		outer.HandleFunc("GET "+root, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, root+"/", http.StatusFound) })
		outer.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
		h = outer
	}
	return h
}

// secure adds security headers and requires a custom header on state-changing
// API calls (a cross-site form cannot set it).
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-TL") != "1" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "en-tête X-TL manquant"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, into any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("requête invalide: %w", err)
	}
	return nil
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// ---- auth ----

func (s *Server) storedHash() string {
	if s.cfg.PasswordHash != "" {
		return s.cfg.PasswordHash
	}
	var h string
	s.st.Get("auth.password", &h)
	return h
}

func (s *Server) cookiePath() string {
	if s.cfg.RootPath == "" {
		return "/"
	}
	return s.cfg.RootPath + "/"
}

func (s *Server) loggedIn(r *http.Request) bool {
	if s.cfg.NoAuth {
		return true
	}
	c, err := r.Cookie(cookieName)
	return err == nil && s.st.ValidSession(c.Value)
}

func (s *Server) authed(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loggedIn(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "connexion requise"})
			return
		}
		next(w, r)
	})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"authenticated": s.loggedIn(r), "needs_setup": !s.cfg.NoAuth && s.storedHash() == "",
		"password_from_env": s.cfg.PasswordHash != "", "no_auth": s.cfg.NoAuth, "version": s.cfg.Version,
	})
}

func (s *Server) startSession(w http.ResponseWriter) {
	tok := newToken()
	s.st.AddSession(tok, sessionTTL)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: s.cookiePath(), HttpOnly: true, Secure: s.cfg.SecureCookie,
		SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds())})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if s.limit.blocked(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "trop d'essais, réessayez dans 15 minutes"})
		return
	}
	var body struct{ Password string }
	if decode(r, &body) != nil {
		writeJSON(w, 400, map[string]string{"error": "requête invalide"})
		return
	}
	h := s.storedHash()
	if h == "" || !checkPassword(h, body.Password) {
		s.limit.fail(ip)
		s.log.Warn("échec de connexion", "ip", ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "mot de passe incorrect"})
		return
	}
	s.startSession(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.st.DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: s.cookiePath(), MaxAge: -1})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if s.cfg.NoAuth || s.storedHash() != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "déjà configuré"})
		return
	}
	var body struct{ Password string }
	if decode(r, &body) != nil || len(body.Password) < 8 {
		writeJSON(w, 400, map[string]string{"error": "le mot de passe doit faire au moins 8 caractères"})
		return
	}
	h, err := hashPassword(body.Password)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	s.st.Set("auth.password", h)
	s.startSession(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) (any, error) {
	if s.cfg.PasswordHash != "" || s.cfg.NoAuth {
		return nil, errors.New("le mot de passe est défini par l'environnement du conteneur")
	}
	var body struct{ Current, New string }
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	if !checkPassword(s.storedHash(), body.Current) {
		return nil, errors.New("mot de passe actuel incorrect")
	}
	if len(body.New) < 8 {
		return nil, errors.New("le nouveau mot de passe doit faire au moins 8 caractères")
	}
	h, err := hashPassword(body.New)
	if err != nil {
		return nil, err
	}
	s.st.DB.Exec(`DELETE FROM sessions`)
	s.st.Set("auth.password", h)
	s.startSession(w)
	return nil, nil
}

// ---- dashboard ----

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) (any, error) {
	acts, _ := s.st.Activity(40, 0)
	indexers, _ := s.st.Indexers()
	for i := range indexers {
		indexers[i].APIKey = ""
	}
	return map[string]any{
		"items": s.st.ItemCounts(), "candidates": s.st.CandidateCounts(), "scan": s.eng.ScanStatus(), "uploads": s.st.UploadCounts(),
		"clients": s.eng.ClientStatuses(), "indexers": indexers, "indexer_status": s.eng.IndexerStatuses(), "activity": acts,
	}, nil
}

func (s *Server) activity(w http.ResponseWriter, r *http.Request) (any, error) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	return s.st.Activity(limit, after)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	var set engine.Settings
	if err := decode(r, &set); err != nil {
		return nil, err
	}
	if set.LinkDir != "" && !filepath.IsAbs(set.LinkDir) {
		return nil, errors.New("le dossier de liens doit être un chemin absolu")
	}
	if set.LinkDir != "" {
		if err := os.MkdirAll(set.LinkDir, 0o755); err != nil {
			return nil, fmt.Errorf("dossier de liens: %w", err)
		}
	}
	if err := s.eng.SaveSettings(set); err != nil {
		return nil, err
	}
	return s.eng.Settings(), nil
}

// ---- clients ----

func (s *Server) listClients(w http.ResponseWriter, r *http.Request) (any, error) {
	list, err := s.st.Clients()
	for i := range list {
		if list[i].Password != "" {
			list[i].Password = secretMask
		}
	}
	return list, err
}

func (s *Server) clientFromBody(r *http.Request) (store.Client, error) {
	var c store.Client
	if err := decode(r, &c); err != nil {
		return c, err
	}
	if r.PathValue("id") != "" {
		c.ID = pathID(r)
	}
	c.URL = strings.TrimSpace(c.URL)
	if c.Name == "" {
		c.Name = c.Kind
	}
	if c.Layout == "" {
		c.Layout = "auto"
	}
	if c.ID != 0 && c.Password == secretMask {
		old, err := s.st.ClientByID(c.ID)
		if err != nil {
			return c, err
		}
		c.Password = old.Password
	}
	for i, m := range c.Mappings {
		if m.Local == "" || m.Remote == "" {
			return c, errors.New("correspondance de chemins incomplète")
		}
		c.Mappings[i] = client.Mapping{Local: filepath.Clean(m.Local), Remote: m.Remote}
	}
	_, err := client.New(c.Config)
	return c, err
}

func (s *Server) saveClient(w http.ResponseWriter, r *http.Request) (any, error) {
	c, err := s.clientFromBody(r)
	if err != nil {
		return nil, err
	}
	if err := s.st.SaveClient(&c); err != nil {
		return nil, err
	}
	s.eng.Reload()
	return c.ID, nil
}

func (s *Server) testClient(w http.ResponseWriter, r *http.Request) (any, error) {
	c, err := s.clientFromBody(r)
	if err != nil {
		return nil, err
	}
	if c.ID == 0 && c.Password == secretMask {
		c.Password = ""
	}
	cl, err := client.New(c.Config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	v, err := cl.Version(ctx)
	if err != nil {
		return nil, err
	}
	list, err := cl.Torrents(ctx)
	if err != nil {
		return nil, err
	}
	// suggest path mappings: client save paths that don't exist here
	var unknown []string
	seen := map[string]bool{}
	for _, t := range list {
		local := c.Mappings.ToLocal(t.SavePath)
		if _, err := os.Stat(local); err != nil && !seen[t.SavePath] && len(unknown) < 5 {
			seen[t.SavePath] = true
			unknown = append(unknown, t.SavePath)
		}
	}
	return map[string]any{"version": v, "torrents": len(list), "unmapped_paths": unknown}, nil
}

func (s *Server) deleteClient(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.st.DeleteClient(pathID(r)); err != nil {
		return nil, err
	}
	s.eng.Reload()
	return nil, nil
}

// ---- indexers ----

func (s *Server) listIndexers(w http.ResponseWriter, r *http.Request) (any, error) {
	list, err := s.st.Indexers()
	for i := range list {
		if list[i].APIKey != "" {
			list[i].APIKey = secretMask
		}
	}
	return list, err
}

func (s *Server) indexerFromBody(r *http.Request) (store.Indexer, error) {
	var x store.Indexer
	if err := decode(r, &x); err != nil {
		return x, err
	}
	if r.PathValue("id") != "" {
		x.ID = pathID(r)
	}
	x.URL = strings.TrimSpace(x.URL)
	if !strings.HasPrefix(x.URL, "http://") && !strings.HasPrefix(x.URL, "https://") {
		return x, errors.New("l'URL Torznab doit commencer par http:// ou https://")
	}
	if x.Name == "" {
		return x, errors.New("nom requis")
	}
	if x.ID != 0 && x.APIKey == secretMask {
		old, err := s.st.IndexerByID(x.ID)
		if err != nil {
			return x, err
		}
		x.APIKey = old.APIKey
	}
	hosts := []string{}
	for _, h := range x.TrackerHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			hosts = append(hosts, h)
		}
	}
	x.TrackerHosts = hosts
	return x, nil
}

func (s *Server) saveIndexer(w http.ResponseWriter, r *http.Request) (any, error) {
	x, err := s.indexerFromBody(r)
	if err != nil {
		return nil, err
	}
	if err := s.st.SaveIndexer(&x); err != nil {
		return nil, err
	}
	s.eng.Reload()
	return x.ID, nil
}

func (s *Server) deleteIndexer(w http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.st.DeleteIndexer(pathID(r)); err != nil {
		return nil, err
	}
	s.eng.Reload()
	return nil, nil
}

func (s *Server) testIndexer(w http.ResponseWriter, r *http.Request) (any, error) {
	x, err := s.indexerFromBody(r)
	if err != nil {
		return nil, err
	}
	c := torznab.New(torznab.Config{Name: x.Name, URL: x.URL, APIKey: x.APIKey, MinInterval: time.Millisecond}, "", nil)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	caps, err := c.Caps(ctx)
	if err != nil {
		return nil, err
	}
	modes := []string{}
	for m := range caps.Modes {
		modes = append(modes, string(m))
	}
	sort.Strings(modes)
	return map[string]any{"modes": modes, "categories": len(caps.Categories)}, nil
}

func (s *Server) importIndexers(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Kind, URL, APIKey string
		Save              bool
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var list []torznab.Discovered
	var err error
	switch body.Kind {
	case "prowlarr":
		list, err = torznab.ImportProwlarr(ctx, body.URL, body.APIKey)
	case "jackett":
		list, err = torznab.ImportJackett(ctx, body.URL, body.APIKey)
	default:
		return nil, errors.New("source inconnue")
	}
	if err != nil {
		return nil, err
	}
	if body.Save {
		existing, _ := s.st.Indexers()
		have := map[string]bool{}
		for _, x := range existing {
			have[x.URL] = true
		}
		n := 0
		for _, d := range list {
			if have[d.URL] {
				continue
			}
			x := store.Indexer{Name: d.Name, URL: d.URL, APIKey: d.APIKey, Enabled: true, MinInterval: 3}
			if s.st.SaveIndexer(&x) == nil {
				n++
			}
		}
		s.eng.Reload()
		return map[string]int{"added": n}, nil
	}
	return list, nil
}

// ---- folders ----

func (s *Server) saveFolder(w http.ResponseWriter, r *http.Request) (any, error) {
	var f store.Folder
	if err := decode(r, &f); err != nil {
		return nil, err
	}
	f.ID = 0
	if r.PathValue("id") != "" {
		f.ID = pathID(r)
	}
	f.Path = filepath.Clean(strings.TrimSpace(f.Path))
	if !filepath.IsAbs(f.Path) {
		return nil, errors.New("chemin absolu requis")
	}
	if st, err := os.Stat(f.Path); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("dossier inaccessible depuis TorrentLinker: %s (montez-le dans le conteneur)", f.Path)
	}
	valid := false
	for _, k := range library.Kinds {
		if f.Kind == k {
			valid = true
		}
	}
	if !valid {
		f.Kind = library.Other
	}
	if f.Depth < library.Auto || f.Depth > 5 {
		return nil, errors.New("profondeur entre 0 et 5, ou automatique")
	}
	if err := s.st.SaveFolder(&f); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errors.New("ce dossier est déjà dans la bibliothèque")
		}
		return nil, err
	}
	s.eng.Scan()
	return f.ID, nil
}

func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) (any, error) {
	err := s.st.DeleteFolder(pathID(r))
	s.eng.Refresh()
	return nil, err
}

// browse lists sub-directories, to pick folders as the container sees them.
func (s *Server) browse(w http.ResponseWriter, r *http.Request) (any, error) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = "/"
	}
	p = filepath.Clean(p)
	entries, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	dirs := []string{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		full := filepath.Join(p, e.Name())
		if st, err := os.Stat(full); err == nil && st.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	return map[string]any{"path": p, "parent": filepath.Dir(p), "dirs": dirs}, nil
}

// ---- items ----

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	f := store.ItemFilter{State: q.Get("state"), Query: q.Get("q"), Source: q.Get("source")}
	f.FolderID, _ = strconv.ParseInt(q.Get("folder"), 10, 64)
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	if f.Limit > 500 {
		f.Limit = 500
	}
	items, total, err := s.st.ListItems(f)
	return map[string]any{"items": items, "total": total}, err
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request) (any, error) {
	it, err := s.st.ItemByID(pathID(r))
	if err != nil {
		return nil, err
	}
	cands, _ := s.st.Candidates(`c.item_id=? ORDER BY c.updated_at DESC`, it.ID)
	return map[string]any{"item": it, "searches": s.st.ItemSearches(it.ID), "candidates": cands}, nil
}

func (s *Server) searchItem(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Query *string `json:"query"`
	}
	if r.ContentLength > 0 {
		if err := decode(r, &body); err != nil {
			return nil, err
		}
	}
	id := pathID(r)
	if _, err := s.st.ItemByID(id); err != nil {
		return nil, err
	}
	if body.Query != nil {
		s.st.SetQueryOverride(id, strings.TrimSpace(*body.Query))
	}
	indexers, _ := s.st.Indexers()
	var ids []int64
	for _, x := range indexers {
		if x.Enabled {
			ids = append(ids, x.ID)
		}
	}
	// forget earlier non-matches so the new search re-evaluates them
	s.st.DB.Exec(`DELETE FROM candidates WHERE item_id=? AND status IN ('no_match','failed')`, id)
	s.st.ForceSearch(id, ids)
	s.eng.Refresh()
	return nil, nil
}

// ---- candidates ----

func (s *Server) listCandidates(w http.ResponseWriter, r *http.Request) (any, error) {
	status := r.URL.Query().Get("status")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	if status == "" {
		return s.st.Candidates(`c.status NOT IN ('no_match','implausible') ORDER BY c.updated_at DESC LIMIT ?`, limit)
	}
	return s.st.Candidates(`c.status=? ORDER BY c.updated_at DESC LIMIT ?`, status, limit)
}

func (s *Server) candidateAction(w http.ResponseWriter, r *http.Request) (any, error) {
	id := pathID(r)
	switch r.PathValue("action") {
	case "accept":
		return nil, s.eng.Accept(id)
	case "reject":
		return nil, s.eng.Reject(id)
	case "start":
		return nil, s.eng.StartPartial(id)
	}
	return nil, errors.New("action inconnue")
}

// ---- torrents & manual search ----

func (s *Server) torrentAction(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		ClientID int64  `json:"client_id"`
		Hash     string `json:"hash"`
		Action   string `json:"action"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return nil, s.eng.TorrentAction(ctx, body.ClientID, body.Hash, body.Action)
}

func (s *Server) manualSearch(w http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	if strings.TrimSpace(q.Get("q")) == "" {
		return nil, errors.New("saisissez une recherche")
	}
	var ids []int64
	for part := range strings.SplitSeq(q.Get("indexers"), ",") {
		if id, err := strconv.ParseInt(part, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	var cats []int
	for part := range strings.SplitSeq(q.Get("cats"), ",") {
		if c, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			cats = append(cats, c)
		}
	}
	return s.eng.ManualSearch(r.Context(), q.Get("q"), q.Get("mode"), ids, cats), nil
}

func (s *Server) grab(w http.ResponseWriter, r *http.Request) (any, error) {
	var g engine.GrabRequest
	if err := decode(r, &g); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	h, err := s.eng.Grab(ctx, g)
	return map[string]string{"hash": h}, err
}

// ---- uploads ----

type uploadSettingsBody struct {
	engine.UploadSettings
	Announce  string `json:"announce"`
	APIKey    string `json:"apikey"`
	TMDbKey   string `json:"tmdb_key"`
	Mediainfo bool   `json:"mediainfo"`
}

func mask(v string) string {
	if v == "" {
		return ""
	}
	return secretMask
}

func (s *Server) getUploadSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	set, sec := s.eng.UploadSettings()
	return uploadSettingsBody{set, mask(sec.Announce), mask(sec.APIKey), mask(sec.TMDbKey), mediainfoAvailable()}, nil
}

func (s *Server) putUploadSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	var b uploadSettingsBody
	if err := decode(r, &b); err != nil {
		return nil, err
	}
	_, old := s.eng.UploadSettings()
	keep := func(v, o string) string {
		if v == secretMask {
			return o
		}
		return strings.TrimSpace(v)
	}
	sec := engine.UploadSecrets{Announce: keep(b.Announce, old.Announce), APIKey: keep(b.APIKey, old.APIKey), TMDbKey: keep(b.TMDbKey, old.TMDbKey)}
	if err := s.eng.SaveUploadSettings(b.UploadSettings, sec); err != nil {
		return nil, err
	}
	return s.getUploadSettings(w, r)
}

type uploadView struct {
	store.Upload
	Progress *float64 `json:"progress,omitempty"`
}

func (s *Server) view(u store.Upload) uploadView {
	v := uploadView{Upload: u}
	if p, ok := s.eng.SendProgress(u.ID); ok {
		v.Progress = &p
	}
	return v
}

func (s *Server) listUploads(w http.ResponseWriter, r *http.Request) (any, error) {
	status := r.URL.Query().Get("status")
	var list []store.Upload
	var err error
	switch status {
	case "":
		list, err = s.st.Uploads(`1=1 ORDER BY u.updated_at DESC LIMIT 500`)
	case "review":
		list, err = s.st.Uploads(`u.status IN ('ready','existing','failed','sending') ORDER BY u.updated_at DESC LIMIT 500`)
	default:
		list, err = s.st.Uploads(`u.status=? ORDER BY u.updated_at DESC LIMIT 500`, status)
	}
	out := make([]uploadView, 0, len(list))
	for _, u := range list {
		u.NFO, u.Description = "", "" // the list stays light; the editor loads them
		out = append(out, s.view(u))
	}
	return out, err
}

func (s *Server) getUpload(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := s.st.UploadByID(pathID(r))
	if err != nil {
		return nil, err
	}
	return s.view(u), nil
}

func (s *Server) putUpload(w http.ResponseWriter, r *http.Request) (any, error) {
	var p engine.UploadPatch
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	u, err := s.eng.UpdateUpload(ctx, pathID(r), p)
	if err != nil {
		return nil, err
	}
	return s.view(*u), nil
}

func (s *Server) uploadOptions(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return s.eng.UploadOptions(ctx, pathID(r))
}

func (s *Server) uploadAction(w http.ResponseWriter, r *http.Request) (any, error) {
	id := pathID(r)
	switch r.PathValue("action") {
	case "send":
		return nil, s.eng.SendUpload(id)
	case "dismiss":
		return nil, s.eng.DismissUpload(id, true)
	case "restore":
		return nil, s.eng.DismissUpload(id, false)
	case "refresh":
		u, err := s.st.UploadByID(id)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		nu, err := s.eng.PrepareUpload(ctx, u.ItemID, engine.PrepareRequest{Category: u.Category, Sub: u.Sub})
		if err != nil {
			return nil, err
		}
		return s.view(*nu), nil
	}
	return nil, errors.New("action inconnue")
}

func (s *Server) prepareUpload(w http.ResponseWriter, r *http.Request) (any, error) {
	var req engine.PrepareRequest
	if r.ContentLength > 0 {
		if err := decode(r, &req); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	u, err := s.eng.PrepareUpload(ctx, pathID(r), req)
	if err != nil {
		return nil, err
	}
	return s.view(*u), nil
}
