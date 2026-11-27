package store

import (
	"database/sql"
	"strings"

	"torrentlinker/internal/client"
	"torrentlinker/internal/library"
	"torrentlinker/internal/match"
)

// ---- clients ----

type Client struct {
	client.Config
	Mappings  client.Mapper `json:"mappings"`
	Layout    string        `json:"layout"` // auto | rename | symlink | hardlink
	Category  string        `json:"category"`
	Enabled   bool          `json:"enabled"`
	LastError string        `json:"last_error"`
	Version   string        `json:"version"`
}

const clientCols = `id,name,kind,url,username,password,mappings,layout,category,enabled,last_error,version`

func scanClient(r interface{ Scan(...any) error }) (Client, error) {
	var c Client
	var maps string
	err := r.Scan(&c.ID, &c.Name, &c.Kind, &c.URL, &c.Username, &c.Password, &maps, &c.Layout, &c.Category, &c.Enabled, &c.LastError, &c.Version)
	unjs(maps, &c.Mappings)
	if c.Mappings == nil {
		c.Mappings = client.Mapper{}
	}
	return c, err
}

func (s *Store) Clients() ([]Client, error) {
	rows, err := s.DB.Query(`SELECT ` + clientCols + ` FROM clients ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Client{}
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ClientByID(id int64) (Client, error) {
	c, err := scanClient(s.DB.QueryRow(`SELECT `+clientCols+` FROM clients WHERE id=?`, id))
	return c, notFound(err)
}

func (s *Store) SaveClient(c *Client) error {
	if c.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO clients(name,kind,url,username,password,mappings,layout,category,enabled) VALUES(?,?,?,?,?,?,?,?,?)`,
			c.Name, c.Kind, c.URL, c.Username, c.Password, js(c.Mappings), c.Layout, c.Category, c.Enabled)
		if err != nil {
			return err
		}
		c.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := s.DB.Exec(`UPDATE clients SET name=?,kind=?,url=?,username=?,password=?,mappings=?,layout=?,category=?,enabled=? WHERE id=?`,
		c.Name, c.Kind, c.URL, c.Username, c.Password, js(c.Mappings), c.Layout, c.Category, c.Enabled, c.ID)
	return err
}

func (s *Store) ClientStatus(id int64, version, lastError string) {
	s.DB.Exec(`UPDATE clients SET version=?, last_error=? WHERE id=?`, version, lastError, id)
}

func (s *Store) DeleteClient(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM clients WHERE id=?`, id)
	s.DB.Exec(`DELETE FROM torrent_cache WHERE client_id=?`, id)
	return err
}

// ---- indexers ----

type Indexer struct {
	ID           int64            `json:"id"`
	Name         string           `json:"name"`
	URL          string           `json:"url"`
	APIKey       string           `json:"apikey,omitempty"`
	Enabled      bool             `json:"enabled"`
	MinInterval  float64          `json:"min_interval"`
	HourlyLimit  int              `json:"hourly_limit"`
	Categories   map[string][]int `json:"categories"` // kind -> ids; empty: from caps
	TrackerHosts []string         `json:"tracker_hosts"`
	Caps         string           `json:"-"`
	LastError    string           `json:"last_error"`
	LastOK       int64            `json:"last_ok"`
}

const indexerCols = `id,name,url,apikey,enabled,min_interval,hourly_limit,categories,tracker_hosts,caps,last_error,last_ok`

func scanIndexer(r interface{ Scan(...any) error }) (Indexer, error) {
	var x Indexer
	var cats, hosts string
	err := r.Scan(&x.ID, &x.Name, &x.URL, &x.APIKey, &x.Enabled, &x.MinInterval, &x.HourlyLimit, &cats, &hosts, &x.Caps, &x.LastError, &x.LastOK)
	unjs(cats, &x.Categories)
	unjs(hosts, &x.TrackerHosts)
	if x.Categories == nil {
		x.Categories = map[string][]int{}
	}
	if x.TrackerHosts == nil {
		x.TrackerHosts = []string{}
	}
	return x, err
}

func (s *Store) Indexers() ([]Indexer, error) {
	rows, err := s.DB.Query(`SELECT ` + indexerCols + ` FROM indexers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Indexer{}
	for rows.Next() {
		x, err := scanIndexer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) IndexerByID(id int64) (Indexer, error) {
	x, err := scanIndexer(s.DB.QueryRow(`SELECT `+indexerCols+` FROM indexers WHERE id=?`, id))
	return x, notFound(err)
}

func (s *Store) SaveIndexer(x *Indexer) error {
	if x.MinInterval <= 0 {
		x.MinInterval = 3
	}
	if x.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO indexers(name,url,apikey,enabled,min_interval,hourly_limit,categories,tracker_hosts) VALUES(?,?,?,?,?,?,?,?)`,
			x.Name, x.URL, x.APIKey, x.Enabled, x.MinInterval, x.HourlyLimit, js(x.Categories), js(x.TrackerHosts))
		if err != nil {
			return err
		}
		x.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := s.DB.Exec(`UPDATE indexers SET name=?,url=?,apikey=?,enabled=?,min_interval=?,hourly_limit=?,categories=?,tracker_hosts=?,caps='' WHERE id=?`,
		x.Name, x.URL, x.APIKey, x.Enabled, x.MinInterval, x.HourlyLimit, js(x.Categories), js(x.TrackerHosts), x.ID)
	return err
}

func (s *Store) IndexerStatus(id int64, lastError string) {
	if lastError == "" {
		s.DB.Exec(`UPDATE indexers SET last_error='', last_ok=? WHERE id=?`, Now(), id)
	} else {
		s.DB.Exec(`UPDATE indexers SET last_error=? WHERE id=?`, lastError, id)
	}
}

func (s *Store) SetIndexerCaps(id int64, caps string) {
	s.DB.Exec(`UPDATE indexers SET caps=? WHERE id=?`, caps, id)
}

// LearnTrackerHosts records announce hosts seen in an indexer's torrents.
func (s *Store) LearnTrackerHosts(id int64, hosts []string) bool {
	x, err := s.IndexerByID(id)
	if err != nil {
		return false
	}
	changed := false
	for _, h := range hosts {
		found := false
		for _, k := range x.TrackerHosts {
			if strings.EqualFold(k, h) {
				found = true
			}
		}
		if !found {
			x.TrackerHosts = append(x.TrackerHosts, h)
			changed = true
		}
	}
	if changed {
		s.DB.Exec(`UPDATE indexers SET tracker_hosts=? WHERE id=?`, js(x.TrackerHosts), id)
	}
	return changed
}

func (s *Store) DeleteIndexer(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM indexers WHERE id=?`, id)
	s.DB.Exec(`DELETE FROM searches WHERE indexer_id=?`, id)
	s.DB.Exec(`DELETE FROM candidates WHERE indexer_id=? AND status NOT IN ('seeding','verifying','verified_partial')`, id)
	return err
}

// ---- folders ----

type Folder struct {
	library.Folder
	Enabled   bool   `json:"enabled"`
	LastScan  int64  `json:"last_scan"`
	LastError string `json:"last_error"`
	Items     int    `json:"items"`
}

func (s *Store) Folders() ([]Folder, error) {
	rows, err := s.DB.Query(`SELECT f.id,f.path,f.depth,f.kind,f.enabled,f.last_scan,f.last_error,
	  (SELECT COUNT(*) FROM items i WHERE i.folder_id=f.id AND i.missing=0) FROM folders f ORDER BY f.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Folder{}
	for rows.Next() {
		var f Folder
		var kind string
		if err := rows.Scan(&f.ID, &f.Path, &f.Depth, &kind, &f.Enabled, &f.LastScan, &f.LastError, &f.Items); err != nil {
			return nil, err
		}
		f.Kind = library.Kind(kind)
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) SaveFolder(f *Folder) error {
	if f.ID == 0 {
		res, err := s.DB.Exec(`INSERT INTO folders(path,depth,kind,enabled) VALUES(?,?,?,?)`, f.Path, f.Depth, string(f.Kind), f.Enabled)
		if err != nil {
			return err
		}
		f.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := s.DB.Exec(`UPDATE folders SET path=?,depth=?,kind=?,enabled=? WHERE id=?`, f.Path, f.Depth, string(f.Kind), f.Enabled, f.ID)
	if err == nil {
		s.DB.Exec(`UPDATE items SET kind=? WHERE folder_id=?`, string(f.Kind), f.ID)
	}
	return err
}

func (s *Store) FolderScanned(id int64, errMsg string) {
	s.DB.Exec(`UPDATE folders SET last_scan=?, last_error=? WHERE id=?`, Now(), errMsg, id)
}

func (s *Store) DeleteFolder(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM folders WHERE id=?`, id)
	if err == nil {
		s.DB.Exec(`DELETE FROM searches WHERE item_id IN (SELECT id FROM items WHERE folder_id=?)`, id)
		s.DB.Exec(`DELETE FROM candidates WHERE status NOT IN ('seeding','verifying','verified_partial') AND item_id IN (SELECT id FROM items WHERE folder_id=?)`, id)
		s.DB.Exec(`DELETE FROM items WHERE folder_id=?`, id)
	}
	return err
}

// ---- items ----

type Item struct {
	ID            int64            `json:"id"`
	FolderID      int64            `json:"folder_id"`
	Source        string           `json:"source"` // library | client
	Path          string           `json:"path"`
	Within        string           `json:"within,omitempty"`
	Kind          string           `json:"kind"`
	Files         map[string]int64 `json:"files,omitempty"`
	Size          int64            `json:"size"`
	Signature     string           `json:"-"`
	State         string           `json:"state"`   // orphan | seeded | partial | unknown
	Covered       []int64          `json:"covered"` // indexer ids whose torrents cover it
	QueryOverride string           `json:"query_override"`
	Missing       bool             `json:"missing"`
	SeenAt        int64            `json:"seen_at"`
}

func (it Item) Library() library.Item {
	return library.Item{Path: it.Path, Files: it.Files, Within: it.Within, Signature: it.Signature}
}

const itemCols = `id,COALESCE(folder_id,0),source,path,within,kind,files,size,signature,state,covered,query_override,missing,seen_at`

func scanItem(r interface{ Scan(...any) error }, withFiles bool) (Item, error) {
	var it Item
	var files, covered string
	err := r.Scan(&it.ID, &it.FolderID, &it.Source, &it.Path, &it.Within, &it.Kind, &files, &it.Size, &it.Signature, &it.State, &covered, &it.QueryOverride, &it.Missing, &it.SeenAt)
	if withFiles {
		unjs(files, &it.Files)
	}
	unjs(covered, &it.Covered)
	if it.Covered == nil {
		it.Covered = []int64{}
	}
	return it, err
}

func (s *Store) ItemByID(id int64) (Item, error) {
	it, err := scanItem(s.DB.QueryRow(`SELECT `+itemCols+` FROM items WHERE id=?`, id), true)
	return it, notFound(err)
}

func (s *Store) ItemByPath(p string) (Item, error) {
	it, err := scanItem(s.DB.QueryRow(`SELECT `+itemCols+` FROM items WHERE path=?`, p), true)
	return it, notFound(err)
}

// AllItems returns present items with their files (for coverage computation).
func (s *Store) AllItems(withFiles bool) ([]Item, error) {
	rows, err := s.DB.Query(`SELECT ` + itemCols + ` FROM items WHERE missing=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		it, err := scanItem(rows, withFiles)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

type ItemFilter struct {
	FolderID int64
	State    string
	Query    string
	Source   string
	Limit    int
	Offset   int
}

type ItemRow struct {
	Item
	Candidates int    `json:"candidates"`
	Review     int    `json:"review"`
	Reseeded   int    `json:"reseeded"`
	Searched   int    `json:"searched"`
	Pending    int    `json:"pending"`
	LastError  string `json:"last_error"`
}

func (s *Store) ListItems(f ItemFilter) ([]ItemRow, int, error) {
	where := []string{"missing=0"}
	args := []any{}
	if f.FolderID > 0 {
		where = append(where, "folder_id=?")
		args = append(args, f.FolderID)
	}
	if f.State != "" {
		where = append(where, "state=?")
		args = append(args, f.State)
	}
	if f.Source != "" {
		where = append(where, "source=?")
		args = append(args, f.Source)
	}
	if f.Query != "" {
		where = append(where, "path LIKE ?")
		args = append(args, "%"+f.Query+"%")
	}
	w := strings.Join(where, " AND ")
	var total int
	s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE `+w, args...).Scan(&total)
	if f.Limit <= 0 {
		f.Limit = 100
	}
	q := `SELECT ` + itemCols + `,
	 (SELECT COUNT(*) FROM candidates c WHERE c.item_id=items.id AND c.status NOT IN ('no_match','implausible')),
	 (SELECT COUNT(*) FROM candidates c WHERE c.item_id=items.id AND c.status='review'),
	 (SELECT COUNT(*) FROM candidates c WHERE c.item_id=items.id AND c.status IN ('seeding','verified_partial','verifying','queued')),
	 (SELECT COUNT(*) FROM searches s WHERE s.item_id=items.id AND s.state='done'),
	 (SELECT COUNT(*) FROM searches s WHERE s.item_id=items.id AND s.state IN ('pending','searching','forced')),
	 (SELECT COALESCE(MAX(error),'') FROM searches s WHERE s.item_id=items.id)
	 FROM items WHERE ` + w + ` ORDER BY path LIMIT ? OFFSET ?`
	rows, err := s.DB.Query(q, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []ItemRow{}
	for rows.Next() {
		var r ItemRow
		var files, covered string
		if err := rows.Scan(&r.ID, &r.FolderID, &r.Source, &r.Path, &r.Within, &r.Kind, &files, &r.Size, &r.Signature, &r.State, &covered, &r.QueryOverride, &r.Missing, &r.SeenAt,
			&r.Candidates, &r.Review, &r.Reseeded, &r.Searched, &r.Pending, &r.LastError); err != nil {
			return nil, 0, err
		}
		unjs(covered, &r.Covered)
		if r.Covered == nil {
			r.Covered = []int64{}
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// CachedFiles implements library.Cache.
type scanCache struct{ s *Store }

func (s *Store) ScanCache() library.Cache { return scanCache{s} }

func (c scanCache) Lookup(path, sig string) (map[string]int64, bool) {
	var files, have string
	if c.s.DB.QueryRow(`SELECT files, signature FROM items WHERE path=?`, path).Scan(&files, &have) != nil || have != sig {
		return nil, false
	}
	var out map[string]int64
	unjs(files, &out)
	return out, out != nil
}

// UpsertItem stores a scanned item; it returns its id and whether its files changed.
func (s *Store) UpsertItem(it Item) (int64, bool, error) {
	now := Now()
	var id int64
	var oldSig string
	var folder any = it.FolderID
	if it.FolderID == 0 {
		folder = nil
	}
	err := s.DB.QueryRow(`SELECT id, signature FROM items WHERE path=?`, it.Path).Scan(&id, &oldSig)
	if err == sql.ErrNoRows {
		res, err := s.DB.Exec(`INSERT INTO items(folder_id,source,path,within,kind,files,size,signature,seen_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			folder, it.Source, it.Path, it.Within, it.Kind, js(it.Files), it.Size, it.Signature, now, now)
		if err != nil {
			return 0, false, err
		}
		id, _ = res.LastInsertId()
		return id, true, nil
	}
	if err != nil {
		return 0, false, err
	}
	changed := oldSig != it.Signature
	if changed {
		_, err = s.DB.Exec(`UPDATE items SET folder_id=?,source=?,within=?,kind=?,files=?,size=?,signature=?,seen_at=?,missing=0 WHERE id=?`,
			folder, it.Source, it.Within, it.Kind, js(it.Files), it.Size, it.Signature, now, id)
		// files changed: earlier verdicts on this item no longer hold
		s.DB.Exec(`DELETE FROM candidates WHERE item_id=? AND status IN ('no_match','implausible','review')`, id)
		s.DB.Exec(`UPDATE searches SET state='pending', next_at=0 WHERE item_id=?`, id)
	} else {
		_, err = s.DB.Exec(`UPDATE items SET folder_id=?,source=?,within=?,kind=?,seen_at=?,missing=0 WHERE id=?`, folder, it.Source, it.Within, it.Kind, now, id)
	}
	return id, changed, err
}

// MarkMissing flags items of a source/folder not seen since a time.
func (s *Store) MarkMissing(folderID int64, source string, before int64) int64 {
	var res sql.Result
	if source == "client" {
		res, _ = s.DB.Exec(`UPDATE items SET missing=1 WHERE source='client' AND seen_at<? AND missing=0`, before)
	} else {
		res, _ = s.DB.Exec(`UPDATE items SET missing=1 WHERE folder_id=? AND seen_at<? AND missing=0`, folderID, before)
	}
	if res == nil {
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}

func (s *Store) SetItemCoverage(id int64, state string, covered []int64) {
	s.DB.Exec(`UPDATE items SET state=?, covered=? WHERE id=?`, state, js(covered), id)
}

func (s *Store) SetQueryOverride(id int64, q string) error {
	_, err := s.DB.Exec(`UPDATE items SET query_override=? WHERE id=?`, q, id)
	return err
}

// ---- searches ----

type Search struct {
	ItemID    int64  `json:"item_id"`
	IndexerID int64  `json:"indexer_id"`
	State     string `json:"state"` // pending | searching | done | error | skipped
	NextAt    int64  `json:"next_at"`
	LastAt    int64  `json:"last_at"`
	Results   int    `json:"results"`
	Error     string `json:"error"`
}

// EnsureSearch creates a pending search unless one exists.
func (s *Store) EnsureSearch(itemID, indexerID int64) {
	s.DB.Exec(`INSERT INTO searches(item_id,indexer_id,state,next_at) VALUES(?,?,'pending',0) ON CONFLICT DO NOTHING`, itemID, indexerID)
}

// SkipSearch marks a search unneeded (item covered on this indexer).
func (s *Store) SkipSearch(itemID, indexerID int64) {
	s.DB.Exec(`UPDATE searches SET state='skipped' WHERE item_id=? AND indexer_id=? AND state IN ('pending','error')`, itemID, indexerID)
}

// ForceSearch makes searches of an item due now.
func (s *Store) ForceSearch(itemID int64, indexerIDs []int64) {
	for _, ix := range indexerIDs {
		s.DB.Exec(`INSERT INTO searches(item_id,indexer_id,state,next_at) VALUES(?,?,'forced',0)
		  ON CONFLICT(item_id,indexer_id) DO UPDATE SET state='forced', next_at=0`, itemID, ix)
	}
}

// NextSearch claims the next due search for an indexer.
func (s *Store) NextSearch(indexerID int64, now int64) (Search, bool) {
	var x Search
	err := s.DB.QueryRow(`UPDATE searches SET state='searching' WHERE rowid = (
	  SELECT s.rowid FROM searches s JOIN items i ON i.id=s.item_id
	  WHERE s.indexer_id=?1 AND s.next_at<=?2 AND i.missing=0 AND (s.state='forced' OR (s.state IN ('pending','done','error')
	    AND i.state != 'partial' AND NOT EXISTS (SELECT 1 FROM json_each(i.covered) WHERE value=s.indexer_id)))
	  ORDER BY s.state='forced' DESC, s.last_at=0 DESC, s.next_at ASC LIMIT 1)
	  RETURNING item_id,indexer_id,state,next_at,last_at,results,error`, indexerID, now).
		Scan(&x.ItemID, &x.IndexerID, &x.State, &x.NextAt, &x.LastAt, &x.Results, &x.Error)
	return x, err == nil
}

func (s *Store) FinishSearch(x Search, state string, nextAt int64, results int, errMsg string) {
	s.DB.Exec(`UPDATE searches SET state=?, next_at=?, last_at=?, results=?, error=? WHERE item_id=? AND indexer_id=?`,
		state, nextAt, Now(), results, errMsg, x.ItemID, x.IndexerID)
}

// ResetStuckSearches returns searches interrupted by a restart to the queue.
func (s *Store) ResetStuckSearches() {
	s.DB.Exec(`UPDATE searches SET state='pending' WHERE state='searching'`) // a forced one runs again on its own schedule
}

type QueueStat struct {
	IndexerID int64 `json:"indexer_id"`
	Due       int   `json:"due"`
	Done      int   `json:"done"`
	Errors    int   `json:"errors"`
}

func (s *Store) SearchQueue(now int64) map[int64]QueueStat {
	out := map[int64]QueueStat{}
	rows, err := s.DB.Query(`SELECT s.indexer_id,
	  SUM(CASE WHEN s.state='forced' OR (s.state IN ('pending','error','done','searching') AND s.next_at<=? AND i.state!='partial'
	      AND NOT EXISTS (SELECT 1 FROM json_each(i.covered) WHERE value=s.indexer_id)) THEN 1 ELSE 0 END),
	  SUM(CASE WHEN s.state='done' THEN 1 ELSE 0 END), SUM(CASE WHEN s.state='error' THEN 1 ELSE 0 END)
	  FROM searches s JOIN items i ON i.id=s.item_id WHERE i.missing=0 GROUP BY s.indexer_id`, now)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var q QueueStat
		rows.Scan(&q.IndexerID, &q.Due, &q.Done, &q.Errors)
		out[q.IndexerID] = q
	}
	return out
}

func (s *Store) ItemSearches(itemID int64) []Search {
	rows, err := s.DB.Query(`SELECT item_id,indexer_id,state,next_at,last_at,results,error FROM searches WHERE item_id=?`, itemID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []Search{}
	for rows.Next() {
		var x Search
		rows.Scan(&x.ItemID, &x.IndexerID, &x.State, &x.NextAt, &x.LastAt, &x.Results, &x.Error)
		out = append(out, x)
	}
	return out
}

// ---- candidates ----

type Candidate struct {
	ID          int64         `json:"id"`
	ItemID      int64         `json:"item_id"`
	IndexerID   int64         `json:"indexer_id"`
	Key         string        `json:"key"`
	Title       string        `json:"title"`
	Size        int64         `json:"size"`
	Seeders     int           `json:"seeders"`
	DetailsURL  string        `json:"details_url"`
	DownloadURL string        `json:"-"`
	InfoHash    string        `json:"infohash"`
	Status      string        `json:"status"`
	Coverage    float64       `json:"coverage"`
	Match       *match.Result `json:"match,omitempty"`
	Reason      string        `json:"reason"`
	ClientID    int64         `json:"client_id"`
	CreatedAt   int64         `json:"created_at"`
	UpdatedAt   int64         `json:"updated_at"`
	// joined
	ItemPath    string `json:"item_path,omitempty"`
	IndexerName string `json:"indexer_name,omitempty"`
}

// Candidate statuses.
const (
	CandNoMatch     = "no_match"
	CandReview      = "review"
	CandQueued      = "queued"
	CandVerifying   = "verifying"
	CandSeeding     = "seeding"
	CandPartialOK   = "verified_partial"
	CandRejected    = "rejected"
	CandFailed      = "failed"
	CandPresent     = "already_present"
	CandRemoved     = "removed"
	CandImplausible = "implausible"
)

const candCols = `c.id,c.item_id,c.indexer_id,c.key,c.title,c.size,c.seeders,c.details_url,c.download_url,c.infohash,c.status,c.coverage,c.match,c.reason,c.client_id,c.created_at,c.updated_at,COALESCE(i.path,''),COALESCE(x.name,'')`

func scanCand(r interface{ Scan(...any) error }) (Candidate, error) {
	var c Candidate
	var m string
	err := r.Scan(&c.ID, &c.ItemID, &c.IndexerID, &c.Key, &c.Title, &c.Size, &c.Seeders, &c.DetailsURL, &c.DownloadURL, &c.InfoHash, &c.Status, &c.Coverage, &m, &c.Reason, &c.ClientID, &c.CreatedAt, &c.UpdatedAt, &c.ItemPath, &c.IndexerName)
	if m != "" {
		c.Match = &match.Result{}
		unjs(m, c.Match)
	}
	return c, err
}

const candFrom = ` FROM candidates c LEFT JOIN items i ON i.id=c.item_id LEFT JOIN indexers x ON x.id=c.indexer_id `

// KnownCandidate returns the status of a candidate already seen for an item.
func (s *Store) KnownCandidate(itemID, indexerID int64, key string) (string, bool) {
	var st string
	err := s.DB.QueryRow(`SELECT status FROM candidates WHERE item_id=? AND indexer_id=? AND key=?`, itemID, indexerID, key).Scan(&st)
	return st, err == nil
}

func (s *Store) SaveCandidate(c *Candidate) error {
	now := Now()
	m := ""
	if c.Match != nil {
		m = js(c.Match)
	}
	err := s.DB.QueryRow(`INSERT INTO candidates(item_id,indexer_id,key,title,size,seeders,details_url,download_url,infohash,status,coverage,match,reason,client_id,created_at,updated_at)
	  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	  ON CONFLICT(item_id,indexer_id,key) DO UPDATE SET title=excluded.title,size=excluded.size,seeders=excluded.seeders,
	   details_url=excluded.details_url,download_url=excluded.download_url,infohash=excluded.infohash,status=excluded.status,
	   coverage=excluded.coverage,match=excluded.match,reason=excluded.reason,updated_at=excluded.updated_at
	  RETURNING id`, c.ItemID, c.IndexerID, c.Key, c.Title, c.Size, c.Seeders, c.DetailsURL, c.DownloadURL, c.InfoHash, c.Status, c.Coverage, m, c.Reason, c.ClientID, now, now).Scan(&c.ID)
	return err
}

func (s *Store) SetCandidateStatus(id int64, status, reason string) {
	s.DB.Exec(`UPDATE candidates SET status=?, reason=?, updated_at=? WHERE id=?`, status, reason, Now(), id)
}

func (s *Store) SetCandidateClient(id, clientID int64) {
	s.DB.Exec(`UPDATE candidates SET client_id=? WHERE id=?`, clientID, id)
}

func (s *Store) CandidateByID(id int64) (Candidate, error) {
	c, err := scanCand(s.DB.QueryRow(`SELECT `+candCols+candFrom+`WHERE c.id=?`, id))
	return c, notFound(err)
}

func (s *Store) Candidates(where string, args ...any) ([]Candidate, error) {
	rows, err := s.DB.Query(`SELECT `+candCols+candFrom+`WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Candidate{}
	for rows.Next() {
		c, err := scanCand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) CandidateCounts() map[string]int {
	out := map[string]int{}
	rows, err := s.DB.Query(`SELECT status, COUNT(*) FROM candidates GROUP BY status`)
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

func (s *Store) ItemCounts() map[string]int {
	out := map[string]int{}
	rows, err := s.DB.Query(`SELECT state, COUNT(*) FROM items WHERE missing=0 GROUP BY state`)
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

// ---- reseeds ----

type Reseed struct {
	Hash        string  `json:"hash"`
	ClientID    int64   `json:"client_id"`
	CandidateID int64   `json:"candidate_id"`
	Partial     bool    `json:"partial"`
	Required    []int   `json:"-"`
	Expected    float64 `json:"expected"`
	LinkDir     string  `json:"link_dir"`
	RecheckedAt int64   `json:"rechecked_at"`
	SawChecking bool    `json:"saw_checking"`
}

func (s *Store) AddReseed(r Reseed) error {
	_, err := s.DB.Exec(`INSERT OR REPLACE INTO reseeds(hash,client_id,candidate_id,partial,required,expected,link_dir,rechecked_at,saw_checking) VALUES(?,?,?,?,?,?,?,?,0)`,
		r.Hash, r.ClientID, r.CandidateID, r.Partial, js(r.Required), r.Expected, r.LinkDir, r.RecheckedAt)
	return err
}

func (s *Store) Reseeds() ([]Reseed, error) {
	rows, err := s.DB.Query(`SELECT hash,client_id,candidate_id,partial,required,expected,link_dir,rechecked_at,saw_checking FROM reseeds`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Reseed{}
	for rows.Next() {
		var r Reseed
		var req string
		rows.Scan(&r.Hash, &r.ClientID, &r.CandidateID, &r.Partial, &req, &r.Expected, &r.LinkDir, &r.RecheckedAt, &r.SawChecking)
		unjs(req, &r.Required)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) SawChecking(hash string) {
	s.DB.Exec(`UPDATE reseeds SET saw_checking=1 WHERE hash=?`, hash)
}
func (s *Store) EndReseed(hash string) { s.DB.Exec(`DELETE FROM reseeds WHERE hash=?`, hash) }

// ---- torrent cache ----

type CachedTorrent struct {
	Files    map[string]int64
	Trackers []string
	SavePath string
}

func (s *Store) TorrentCache(clientID int64) map[string]CachedTorrent {
	out := map[string]CachedTorrent{}
	rows, err := s.DB.Query(`SELECT hash,files,trackers,save_path FROM torrent_cache WHERE client_id=?`, clientID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var h, f, t string
		var c CachedTorrent
		rows.Scan(&h, &f, &t, &c.SavePath)
		unjs(f, &c.Files)
		unjs(t, &c.Trackers)
		out[h] = c
	}
	return out
}

func (s *Store) CacheTorrent(clientID int64, hash string, c CachedTorrent) {
	s.DB.Exec(`INSERT OR REPLACE INTO torrent_cache(client_id,hash,files,trackers,save_path) VALUES(?,?,?,?,?)`, clientID, hash, js(c.Files), js(c.Trackers), c.SavePath)
}

func (s *Store) ForgetTorrents(clientID int64, keep map[string]bool) {
	cache := s.TorrentCache(clientID)
	for h := range cache {
		if !keep[h] {
			s.DB.Exec(`DELETE FROM torrent_cache WHERE client_id=? AND hash=?`, clientID, h)
		}
	}
}

func (s *Store) ForgetTorrent(clientID int64, hash string) {
	s.DB.Exec(`DELETE FROM torrent_cache WHERE client_id=? AND hash=?`, clientID, hash)
}
