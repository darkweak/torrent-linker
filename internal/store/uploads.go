package store

import (
	"encoding/json"

	"torrentlinker/internal/mediainfo"
	"torrentlinker/internal/upload"
)

const uploadsSchema = `
CREATE TABLE IF NOT EXISTS uploads (
  id INTEGER PRIMARY KEY, item_id INTEGER NOT NULL UNIQUE, status TEXT NOT NULL,
  category INTEGER NOT NULL, sub INTEGER NOT NULL, name TEXT NOT NULL, suggested TEXT NOT NULL DEFAULT '',
  team TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]', nfo TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '', refusals TEXT NOT NULL DEFAULT '[]', warnings TEXT NOT NULL DEFAULT '[]',
  hints TEXT NOT NULL DEFAULT '{}', options TEXT NOT NULL DEFAULT '{}', existing TEXT NOT NULL DEFAULT '[]',
  extra TEXT NOT NULL DEFAULT '{}', facts TEXT NOT NULL DEFAULT '{}', tmdb TEXT NOT NULL DEFAULT '',
  draft_id INTEGER NOT NULL DEFAULT 0, infohash TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  signature TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0, query TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS uploads_status ON uploads(status);
`

// Upload statuses.
const (
	UpReady     = "ready"     // no refusal, nothing similar on the tracker: can be sent
	UpExisting  = "existing"  // similar releases exist on the tracker: to check
	UpBlocked   = "blocked"   // a refusal prevents sending
	UpSending   = "sending"   // torrent being made, draft being saved
	UpSent      = "sent"      // draft saved on C411, torrent queued for seeding
	UpFailed    = "failed"    // sending failed
	UpDismissed = "dismissed" // the user does not want it
)

type Upload struct {
	ID          int64                       `json:"id"`
	ItemID      int64                       `json:"item_id"`
	Status      string                      `json:"status"`
	Category    int                         `json:"category"`
	Sub         int                         `json:"sub"`
	Name        string                      `json:"name"`
	Suggested   string                      `json:"suggested"`
	Team        string                      `json:"team"`
	Files       []upload.File               `json:"files"`
	NFO         string                      `json:"nfo"`
	Description string                      `json:"description"`
	Refusals    []upload.Issue              `json:"refusals"`
	Warnings    []upload.Issue              `json:"warnings"`
	Hints       map[string][]string         `json:"hints"`
	Options     map[int][]int               `json:"options"`
	Existing    []upload.Existing           `json:"existing"`
	Extra       map[string]any              `json:"-"`
	Facts       map[string]*mediainfo.Facts `json:"-"`
	TMDb        *upload.TMDb                `json:"tmdb,omitempty"`
	DraftID     int                         `json:"draft_id"`
	InfoHash    string                      `json:"infohash"`
	Error       string                      `json:"error"`
	Signature   string                      `json:"-"`
	Size        int64                       `json:"size"`
	Query       string                      `json:"query"`
	CreatedAt   int64                       `json:"created_at"`
	UpdatedAt   int64                       `json:"updated_at"`
	ItemPath    string                      `json:"item_path"`
}

func (s *Store) migrateUploads() error {
	_, err := s.DB.Exec(uploadsSchema)
	return err
}

const uploadCols = `u.id,u.item_id,u.status,u.category,u.sub,u.name,u.suggested,u.team,u.files,u.nfo,u.description,u.refusals,u.warnings,
u.hints,u.options,u.existing,u.extra,u.facts,u.tmdb,u.draft_id,u.infohash,u.error,u.signature,u.size,u.query,u.created_at,u.updated_at,COALESCE(i.path,'')`

func scanUpload(r interface{ Scan(...any) error }) (Upload, error) {
	var u Upload
	var files, refusals, warnings, hints, options, existing, extra, facts, tmdb string
	err := r.Scan(&u.ID, &u.ItemID, &u.Status, &u.Category, &u.Sub, &u.Name, &u.Suggested, &u.Team, &files, &u.NFO, &u.Description,
		&refusals, &warnings, &hints, &options, &existing, &extra, &facts, &tmdb, &u.DraftID, &u.InfoHash, &u.Error, &u.Signature,
		&u.Size, &u.Query, &u.CreatedAt, &u.UpdatedAt, &u.ItemPath)
	unjs(files, &u.Files)
	unjs(refusals, &u.Refusals)
	unjs(warnings, &u.Warnings)
	unjs(hints, &u.Hints)
	unjs(options, &u.Options)
	unjs(existing, &u.Existing)
	unjs(extra, &u.Extra)
	unjs(facts, &u.Facts)
	if tmdb != "" {
		u.TMDb = &upload.TMDb{}
		var raw struct {
			upload.TMDb
			Raw map[string]any `json:"raw"`
		}
		if json.Unmarshal([]byte(tmdb), &raw) == nil {
			*u.TMDb = raw.TMDb
			u.TMDb.Raw = raw.Raw
		}
	}
	if u.Refusals == nil {
		u.Refusals = []upload.Issue{}
	}
	if u.Warnings == nil {
		u.Warnings = []upload.Issue{}
	}
	if u.Existing == nil {
		u.Existing = []upload.Existing{}
	}
	if u.Options == nil {
		u.Options = map[int][]int{}
	}
	return u, err
}

const uploadFrom = ` FROM uploads u LEFT JOIN items i ON i.id=u.item_id `

func (s *Store) Uploads(where string, args ...any) ([]Upload, error) {
	rows, err := s.DB.Query(`SELECT `+uploadCols+uploadFrom+`WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Upload{}
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) UploadByID(id int64) (Upload, error) {
	u, err := scanUpload(s.DB.QueryRow(`SELECT `+uploadCols+uploadFrom+`WHERE u.id=?`, id))
	return u, notFound(err)
}

func (s *Store) UploadByItem(itemID int64) (Upload, error) {
	u, err := scanUpload(s.DB.QueryRow(`SELECT `+uploadCols+uploadFrom+`WHERE u.item_id=?`, itemID))
	return u, notFound(err)
}

func (s *Store) SaveUpload(u *Upload) error {
	now := Now()
	tmdb := ""
	if u.TMDb != nil {
		tmdb = js(struct {
			upload.TMDb
			Raw map[string]any `json:"raw"`
		}{*u.TMDb, u.TMDb.Raw})
	}
	args := []any{u.ItemID, u.Status, u.Category, u.Sub, u.Name, u.Suggested, u.Team, js(u.Files), u.NFO, u.Description,
		js(u.Refusals), js(u.Warnings), js(u.Hints), js(u.Options), js(u.Existing), js(u.Extra), js(u.Facts), tmdb,
		u.DraftID, u.InfoHash, u.Error, u.Signature, u.Size, u.Query}
	if u.ID == 0 {
		err := s.DB.QueryRow(`INSERT INTO uploads(item_id,status,category,sub,name,suggested,team,files,nfo,description,refusals,warnings,
		  hints,options,existing,extra,facts,tmdb,draft_id,infohash,error,signature,size,query,created_at,updated_at)
		  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		  ON CONFLICT(item_id) DO UPDATE SET status=excluded.status,category=excluded.category,sub=excluded.sub,name=excluded.name,
		  suggested=excluded.suggested,team=excluded.team,files=excluded.files,nfo=excluded.nfo,description=excluded.description,
		  refusals=excluded.refusals,warnings=excluded.warnings,hints=excluded.hints,options=excluded.options,existing=excluded.existing,
		  extra=excluded.extra,facts=excluded.facts,tmdb=excluded.tmdb,error=excluded.error,signature=excluded.signature,size=excluded.size,
		  query=excluded.query,updated_at=excluded.updated_at RETURNING id`, append(args, now, now)...).Scan(&u.ID)
		return err
	}
	_, err := s.DB.Exec(`UPDATE uploads SET item_id=?,status=?,category=?,sub=?,name=?,suggested=?,team=?,files=?,nfo=?,description=?,
	  refusals=?,warnings=?,hints=?,options=?,existing=?,extra=?,facts=?,tmdb=?,draft_id=?,infohash=?,error=?,signature=?,size=?,query=?,
	  updated_at=? WHERE id=?`, append(args, now, u.ID)...)
	return err
}

func (s *Store) SetUploadStatus(id int64, status, errMsg string) {
	s.DB.Exec(`UPDATE uploads SET status=?, error=?, updated_at=? WHERE id=?`, status, errMsg, Now(), id)
}

func (s *Store) UploadSent(id int64, draftID int, hash string) {
	s.DB.Exec(`UPDATE uploads SET status=?, draft_id=?, infohash=?, error='', updated_at=? WHERE id=?`, UpSent, draftID, hash, Now(), id)
}

func (s *Store) UploadCounts() map[string]int {
	out := map[string]int{}
	rows, err := s.DB.Query(`SELECT status, COUNT(*) FROM uploads GROUP BY status`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		rows.Scan(&st, &n)
		out[st] = n
	}
	return out
}

// UploadCandidates lists orphan library items searched on the C411 indexer
// without any usable match, and not prepared yet (or changed since).
func (s *Store) UploadCandidates(indexerID int64, limit int) ([]Item, error) {
	rows, err := s.DB.Query(`SELECT `+itemCols+` FROM items WHERE missing=0 AND source='library' AND state='orphan'
	  AND EXISTS (SELECT 1 FROM searches s WHERE s.item_id=items.id AND s.indexer_id=? AND s.state='done' AND s.last_at>0)
	  AND NOT EXISTS (SELECT 1 FROM candidates c WHERE c.item_id=items.id AND c.status IN ('review','queued','verifying','seeding','verified_partial','already_present'))
	  AND NOT EXISTS (SELECT 1 FROM uploads u WHERE u.item_id=items.id AND (u.signature=items.signature OR u.status IN ('sent','sending','dismissed')))
	  ORDER BY items.id LIMIT ?`, indexerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ResetSendingUploads() {
	s.DB.Exec(`UPDATE uploads SET status=?, error='interrompu par un redémarrage' WHERE status=?`, UpFailed, UpSending)
}
