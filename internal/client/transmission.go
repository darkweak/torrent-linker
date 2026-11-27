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
	"path"
	"strings"
	"sync"
)

// Transmission drives the Transmission RPC (3.0+; labels need RPC 16).
type Transmission struct {
	endpoint   string
	user, pass string
	http       *http.Client
	mu         sync.Mutex
	session    string
}

func (t *Transmission) Kind() string { return "transmission" }

// CanRename: Transmission only renames a path's last component in place.
func (t *Transmission) CanRename() bool { return false }

func (t *Transmission) call(ctx context.Context, method string, args any, into any) error {
	payload, _ := json.Marshal(map[string]any{"method": method, "arguments": args})
	for range 2 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		t.mu.Lock()
		req.Header.Set("X-Transmission-Session-Id", t.session)
		t.mu.Unlock()
		if t.user != "" || t.pass != "" {
			req.SetBasicAuth(t.user, t.pass)
		}
		resp, err := t.http.Do(req)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if resp.StatusCode == 409 {
			t.mu.Lock()
			t.session = resp.Header.Get("X-Transmission-Session-Id")
			t.mu.Unlock()
			continue
		}
		if resp.StatusCode == 401 {
			return errors.New("Transmission: identifiants refusés")
		}
		if resp.StatusCode != 200 {
			return fmt.Errorf("Transmission: HTTP %d", resp.StatusCode)
		}
		var r struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(body, &r); err != nil {
			return err
		}
		if r.Result != "success" {
			return fmt.Errorf("Transmission %s: %s", method, r.Result)
		}
		if into != nil {
			return json.Unmarshal(r.Arguments, into)
		}
		return nil
	}
	return errors.New("Transmission: session refusée")
}

func (t *Transmission) Version(ctx context.Context) (string, error) {
	var s struct {
		Version string `json:"version"`
	}
	if err := t.call(ctx, "session-get", map[string]any{"fields": []string{"version"}}, &s); err != nil {
		return "", err
	}
	return "Transmission " + s.Version, nil
}

var trFields = []string{"hashString", "name", "downloadDir", "status", "percentDone", "totalSize", "sizeWhenDone", "labels",
	"trackers", "uploadRatio", "rateUpload", "rateDownload", "uploadedEver", "peersSendingToUs", "peersGettingFromUs",
	"addedDate", "error", "errorString", "recheckProgress"}

type trTorrent struct {
	Hash        string   `json:"hashString"`
	Name        string   `json:"name"`
	DownloadDir string   `json:"downloadDir"`
	Status      int      `json:"status"`
	PercentDone float64  `json:"percentDone"`
	TotalSize   int64    `json:"totalSize"`
	Labels      []string `json:"labels"`
	Trackers    []struct {
		Announce string `json:"announce"`
	} `json:"trackers"`
	Ratio     float64 `json:"uploadRatio"`
	Up        int64   `json:"rateUpload"`
	Dl        int64   `json:"rateDownload"`
	Uploaded  int64   `json:"uploadedEver"`
	Seeds     int     `json:"peersSendingToUs"`
	Peers     int     `json:"peersGettingFromUs"`
	Added     int64   `json:"addedDate"`
	Err       int     `json:"error"`
	ErrString string  `json:"errorString"`
	Files     []struct {
		Name   string `json:"name"`
		Length int64  `json:"length"`
	} `json:"files"`
	Wanted     []any  `json:"wanted"`
	Pieces     string `json:"pieces"`
	PieceCount int    `json:"pieceCount"`
}

func (x trTorrent) torrent() Torrent {
	states := []string{StatePaused, StateChecking, StateChecking, StateQueued, StateDownloading, StateQueued, StateSeeding}
	t := Torrent{Hash: strings.ToLower(x.Hash), Name: x.Name, SavePath: x.DownloadDir, Progress: x.PercentDone, Size: x.TotalSize,
		Tags: x.Labels, Ratio: x.Ratio, UpSpeed: x.Up, DlSpeed: x.Dl, Uploaded: x.Uploaded, Seeds: x.Seeds, Peers: x.Peers, AddedOn: x.Added}
	if x.Status >= 0 && x.Status < len(states) {
		t.State = states[x.Status]
	}
	t.RawState = t.State
	if x.Err == 3 {
		t.State, t.Error = StateError, x.ErrString
	}
	if len(x.Trackers) > 0 {
		t.Tracker = trackerHost(x.Trackers[0].Announce)
	}
	if t.Ratio < 0 {
		t.Ratio = 0
	}
	return t
}

func (t *Transmission) get(ctx context.Context, ids []string, fields []string) ([]trTorrent, error) {
	args := map[string]any{"fields": fields}
	if ids != nil {
		args["ids"] = ids
	}
	var r struct {
		Torrents []trTorrent `json:"torrents"`
	}
	err := t.call(ctx, "torrent-get", args, &r)
	return r.Torrents, err
}

func (t *Transmission) Torrents(ctx context.Context) ([]Torrent, error) {
	list, err := t.get(ctx, nil, trFields)
	if err != nil {
		return nil, err
	}
	out := make([]Torrent, len(list))
	for i, x := range list {
		out[i] = x.torrent()
	}
	return out, nil
}

func (t *Transmission) Torrent(ctx context.Context, hash string) (*Torrent, error) {
	list, err := t.get(ctx, []string{hash}, trFields)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	x := list[0].torrent()
	return &x, nil
}

func (t *Transmission) Files(ctx context.Context, hash string) ([]File, error) {
	list, err := t.get(ctx, []string{hash}, []string{"files", "wanted"})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("torrent introuvable")
	}
	out := make([]File, len(list[0].Files))
	for i, f := range list[0].Files {
		prio := 1
		if i < len(list[0].Wanted) {
			switch w := list[0].Wanted[i].(type) {
			case bool:
				if !w {
					prio = 0
				}
			case float64:
				if w == 0 {
					prio = 0
				}
			}
		}
		out[i] = File{Index: i, Path: f.Name, Size: f.Length, Priority: prio}
	}
	return out, nil
}

func (t *Transmission) Trackers(ctx context.Context, hash string) ([]string, error) {
	list, err := t.get(ctx, []string{hash}, []string{"trackers"})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	var out []string
	for _, tr := range list[0].Trackers {
		if h := trackerHost(tr.Announce); h != "" {
			out = append(out, h)
		}
	}
	return out, nil
}

func (t *Transmission) Add(ctx context.Context, data []byte, opt AddOptions) error {
	args := map[string]any{"metainfo": base64.StdEncoding.EncodeToString(data), "paused": opt.Paused}
	if opt.SavePath != "" {
		args["download-dir"] = opt.SavePath
	}
	if len(opt.Tags) > 0 || opt.Category != "" {
		labels := append([]string{}, opt.Tags...)
		if opt.Category != "" {
			labels = append(labels, opt.Category)
		}
		args["labels"] = labels
	}
	var r map[string]json.RawMessage
	if err := t.call(ctx, "torrent-add", args, &r); err != nil {
		return err
	}
	if _, dup := r["torrent-duplicate"]; dup {
		return ErrAlreadyPresent
	}
	return nil
}

func (t *Transmission) Rename(ctx context.Context, hash, oldPath, newPath string) error {
	if path.Dir(oldPath) != path.Dir(newPath) {
		return errors.New("Transmission ne renomme qu'un nom à la fois, sans changer de dossier")
	}
	return t.call(ctx, "torrent-rename-path", map[string]any{"ids": []string{hash}, "path": oldPath, "name": path.Base(newPath)}, nil)
}

func (t *Transmission) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	if len(indexes) == 0 {
		return nil
	}
	return t.call(ctx, "torrent-set", map[string]any{"ids": []string{hash}, "files-unwanted": indexes}, nil)
}

func (t *Transmission) simple(ctx context.Context, method, hash string) error {
	return t.call(ctx, method, map[string]any{"ids": []string{hash}}, nil)
}

func (t *Transmission) Recheck(ctx context.Context, hash string) error {
	return t.simple(ctx, "torrent-verify", hash)
}
func (t *Transmission) Start(ctx context.Context, hash string) error {
	return t.simple(ctx, "torrent-start", hash)
}
func (t *Transmission) Stop(ctx context.Context, hash string) error {
	return t.simple(ctx, "torrent-stop", hash)
}

func (t *Transmission) Remove(ctx context.Context, hash string) error {
	return t.call(ctx, "torrent-remove", map[string]any{"ids": []string{hash}, "delete-local-data": false}, nil)
}

func (t *Transmission) Pieces(ctx context.Context, hash string) ([]bool, error) {
	list, err := t.get(ctx, []string{hash}, []string{"pieces", "pieceCount"})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	bits, err := base64.StdEncoding.DecodeString(list[0].Pieces)
	if err != nil {
		return nil, err
	}
	out := make([]bool, list[0].PieceCount)
	for i := range out {
		if i/8 < len(bits) {
			out[i] = bits[i/8]&(0x80>>(i%8)) != 0
		}
	}
	return out, nil
}
