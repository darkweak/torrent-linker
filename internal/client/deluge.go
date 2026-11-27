package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Deluge drives the Deluge Web UI JSON-RPC (2.x).
type Deluge struct {
	endpoint string
	pass     string
	http     *http.Client
	mu       sync.Mutex
	ready    bool
	id       atomic.Int64
}

func (d *Deluge) Kind() string    { return "deluge" }
func (d *Deluge) CanRename() bool { return true }

type rpcError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (d *Deluge) raw(ctx context.Context, method string, params []any, into any) error {
	if params == nil {
		params = []any{}
	}
	payload, _ := json.Marshal(map[string]any{"method": method, "params": params, "id": d.id.Add(1)})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Deluge: HTTP %d", resp.StatusCode)
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return err
	}
	if r.Error != nil {
		if r.Error.Code == 1 { // not authenticated
			return errNotAuth
		}
		return fmt.Errorf("Deluge %s: %s", method, r.Error.Message)
	}
	if into != nil {
		return json.Unmarshal(r.Result, into)
	}
	return nil
}

var errNotAuth = errors.New("Deluge: non authentifié")

func (d *Deluge) connect(ctx context.Context) error {
	var ok bool
	if err := d.raw(ctx, "auth.login", []any{d.pass}, &ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("Deluge: mot de passe refusé")
	}
	var connected bool
	if err := d.raw(ctx, "web.connected", nil, &connected); err != nil {
		return err
	}
	if !connected {
		var hosts [][]any
		if err := d.raw(ctx, "web.get_hosts", nil, &hosts); err != nil {
			return err
		}
		if len(hosts) == 0 {
			return errors.New("Deluge: aucun démon configuré dans l'interface web")
		}
		if err := d.raw(ctx, "web.connect", []any{hosts[0][0]}, nil); err != nil {
			return err
		}
		for i := 0; i < 50 && !connected; i++ { // web.connect returns before the link is up
			time.Sleep(100 * time.Millisecond)
			if err := d.raw(ctx, "web.connected", nil, &connected); err != nil {
				return err
			}
		}
		if !connected {
			return errors.New("Deluge: l'interface web n'arrive pas à joindre le démon")
		}
	}
	d.ready = true
	return nil
}

func (d *Deluge) call(ctx context.Context, method string, params []any, into any) error {
	for range 2 {
		d.mu.Lock()
		if !d.ready {
			if err := d.connect(ctx); err != nil {
				d.mu.Unlock()
				return err
			}
		}
		d.mu.Unlock()
		err := d.raw(ctx, method, params, into)
		if errors.Is(err, errNotAuth) || (err != nil && strings.Contains(err.Error(), "Not connected")) {
			d.mu.Lock()
			d.ready = false
			d.mu.Unlock()
			continue
		}
		return err
	}
	return errNotAuth
}

func (d *Deluge) Version(ctx context.Context) (string, error) {
	var v string
	if err := d.call(ctx, "daemon.get_version", nil, &v); err == nil {
		return "Deluge " + v, nil
	}
	if err := d.call(ctx, "core.get_libtorrent_version", nil, &v); err != nil {
		return "", err
	}
	return "Deluge (libtorrent " + v + ")", nil
}

var dlKeys = []string{"name", "save_path", "state", "progress", "total_wanted", "total_size", "tracker_host", "ratio",
	"upload_payload_rate", "download_payload_rate", "total_uploaded", "num_seeds", "num_peers", "time_added", "label", "message"}

type dlTorrent struct {
	Name      string  `json:"name"`
	SavePath  string  `json:"save_path"`
	State     string  `json:"state"`
	Progress  float64 `json:"progress"`
	TotalSize int64   `json:"total_size"`
	Tracker   string  `json:"tracker_host"`
	Ratio     float64 `json:"ratio"`
	Up        float64 `json:"upload_payload_rate"`
	Dl        float64 `json:"download_payload_rate"`
	Uploaded  int64   `json:"total_uploaded"`
	Seeds     int     `json:"num_seeds"`
	Peers     int     `json:"num_peers"`
	Added     float64 `json:"time_added"`
	Label     string  `json:"label"`
	Message   string  `json:"message"`
	Files     []struct {
		Index int    `json:"index"`
		Path  string `json:"path"`
		Size  int64  `json:"size"`
	} `json:"files"`
	Priorities []int `json:"file_priorities"`
	Trackers   []struct {
		URL string `json:"url"`
	} `json:"trackers"`
}

func (x dlTorrent) torrent(hash string) Torrent {
	state := map[string]string{"Checking": StateChecking, "Allocating": StateChecking, "Moving": StateChecking, "Paused": StatePaused,
		"Seeding": StateSeeding, "Downloading": StateDownloading, "Queued": StateQueued, "Error": StateError}[x.State]
	if state == "" {
		state = StateDownloading
	}
	t := Torrent{Hash: strings.ToLower(hash), Name: x.Name, SavePath: x.SavePath, State: state, RawState: x.State,
		Progress: x.Progress / 100, Size: x.TotalSize, Category: x.Label, Tracker: strings.ToLower(x.Tracker), Ratio: x.Ratio,
		UpSpeed: int64(x.Up), DlSpeed: int64(x.Dl), Uploaded: x.Uploaded, Seeds: x.Seeds, Peers: x.Peers, AddedOn: int64(x.Added)}
	if state == StateError {
		t.Error = x.Message
	}
	if t.Ratio < 0 {
		t.Ratio = 0
	}
	return t
}

func (d *Deluge) Torrents(ctx context.Context) ([]Torrent, error) {
	var m map[string]dlTorrent
	if err := d.call(ctx, "core.get_torrents_status", []any{map[string]any{}, dlKeys}, &m); err != nil {
		return nil, err
	}
	out := make([]Torrent, 0, len(m))
	for h, x := range m {
		out = append(out, x.torrent(h))
	}
	return out, nil
}

func (d *Deluge) status(ctx context.Context, hash string, keys []string) (*dlTorrent, error) {
	var x map[string]json.RawMessage
	if err := d.call(ctx, "core.get_torrent_status", []any{hash, keys}, &x); err != nil {
		return nil, err
	}
	if len(x) == 0 {
		return nil, nil
	}
	b, _ := json.Marshal(x)
	var t dlTorrent
	return &t, json.Unmarshal(b, &t)
}

func (d *Deluge) Torrent(ctx context.Context, hash string) (*Torrent, error) {
	x, err := d.status(ctx, hash, dlKeys)
	if err != nil || x == nil {
		return nil, err
	}
	t := x.torrent(hash)
	return &t, nil
}

func (d *Deluge) Files(ctx context.Context, hash string) ([]File, error) {
	x, err := d.status(ctx, hash, []string{"files", "file_priorities"})
	if err != nil {
		return nil, err
	}
	if x == nil {
		return nil, errors.New("torrent introuvable")
	}
	out := make([]File, len(x.Files))
	for i, f := range x.Files {
		prio := 1
		if f.Index < len(x.Priorities) {
			prio = x.Priorities[f.Index]
		}
		out[i] = File{Index: f.Index, Path: f.Path, Size: f.Size, Priority: prio}
	}
	return out, nil
}

func (d *Deluge) Trackers(ctx context.Context, hash string) ([]string, error) {
	x, err := d.status(ctx, hash, []string{"trackers"})
	if err != nil || x == nil {
		return nil, err
	}
	var out []string
	for _, t := range x.Trackers {
		if h := trackerHost(t.URL); h != "" {
			out = append(out, h)
		}
	}
	return out, nil
}

func (d *Deluge) Add(ctx context.Context, data []byte, opt AddOptions) error {
	opts := map[string]any{"add_paused": opt.Paused, "seed_mode": false}
	if opt.SavePath != "" {
		opts["download_location"] = opt.SavePath
	}
	var id *string
	err := d.call(ctx, "core.add_torrent_file", []any{"file.torrent", base64.StdEncoding.EncodeToString(data), opts}, &id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "already") {
			return ErrAlreadyPresent
		}
		return err
	}
	if id == nil {
		return ErrAlreadyPresent
	}
	label := opt.Category
	if label == "" && len(opt.Tags) > 0 {
		label = opt.Tags[0]
	}
	if label != "" { // needs the Label plugin; best effort
		label = strings.ToLower(strings.NewReplacer(":", "-", " ", "-").Replace(label))
		_ = d.call(ctx, "label.add", []any{label}, nil)
		_ = d.call(ctx, "label.set_torrent", []any{*id, label}, nil)
	}
	return nil
}

func (d *Deluge) Rename(ctx context.Context, hash, oldPath, newPath string) error {
	files, err := d.Files(ctx, hash)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.Path == oldPath {
			if err := d.call(ctx, "core.rename_files", []any{hash, [][]any{{f.Index, newPath}}}, nil); err != nil {
				return err
			}
			// Deluge keeps listing the original names after a rename (its cached
			// torrent_info is not refreshed), so the rename cannot be observed:
			// leave libtorrent time to apply it.
			time.Sleep(1500 * time.Millisecond)
			return nil
		}
	}
	return fmt.Errorf("fichier introuvable dans le torrent: %s", oldPath)
}

func (d *Deluge) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	if len(indexes) == 0 {
		return nil
	}
	files, err := d.Files(ctx, hash)
	if err != nil {
		return err
	}
	prio := make([]int, len(files))
	for i := range prio {
		prio[i] = 4
	}
	for _, f := range files {
		if f.Index < len(prio) {
			prio[f.Index] = max(f.Priority, 1)
		}
	}
	for _, i := range indexes {
		if i < len(prio) {
			prio[i] = 0
		}
	}
	return d.call(ctx, "core.set_torrent_options", []any{[]string{hash}, map[string]any{"file_priorities": prio}}, nil)
}

func (d *Deluge) Recheck(ctx context.Context, hash string) error {
	return d.call(ctx, "core.force_recheck", []any{[]string{hash}}, nil)
}
func (d *Deluge) Start(ctx context.Context, hash string) error {
	return d.call(ctx, "core.resume_torrent", []any{hash}, nil)
}
func (d *Deluge) Stop(ctx context.Context, hash string) error {
	return d.call(ctx, "core.pause_torrent", []any{hash}, nil)
}
func (d *Deluge) Remove(ctx context.Context, hash string) error {
	return d.call(ctx, "core.remove_torrent", []any{hash, false}, nil)
}
func (d *Deluge) Pieces(ctx context.Context, hash string) ([]bool, error) { return nil, nil }
