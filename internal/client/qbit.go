package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// QBit drives qBittorrent's WebUI API v2 (4.1+ and 5.x).
type QBit struct {
	base       *url.URL
	user, pass string
	http       *http.Client
	mu         sync.Mutex
	loggedIn   bool
	v5         int // 0 unknown, 1 yes (start/stop), -1 no (resume/pause)
}

func (q *QBit) Kind() string    { return "qbittorrent" }
func (q *QBit) CanRename() bool { return true }

func (q *QBit) url(p string) string {
	u := *q.base
	p, query, _ := strings.Cut(p, "?")
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v2/" + p
	u.RawQuery = query
	return u.String()
}

func (q *QBit) login(ctx context.Context) error {
	form := url.Values{"username": {q.user}, "password": {q.pass}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, q.url("auth/login"), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	q.setHost(ctx, req)
	resp, err := q.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 403 {
		return errors.New("qBittorrent: IP bannie après trop d'échecs de connexion")
	}
	text := strings.TrimSpace(string(body))
	switch {
	case resp.StatusCode == 200 && text == "Fails.":
		return errors.New("qBittorrent: identifiants refusés (nom d'utilisateur ou mot de passe incorrect)")
	case resp.StatusCode == 401 && text == "Fails.":
		return errors.New("qBittorrent: identifiants refusés (nom d'utilisateur ou mot de passe incorrect)")
	case resp.StatusCode == 404:
		return fmt.Errorf("qBittorrent: API introuvable à %s (vérifiez l'adresse : http(s)://hôte:port, sans /api/v2 ni #)", q.url("auth/login"))
	case resp.StatusCode == 400 || resp.StatusCode == 401:
		return fmt.Errorf("qBittorrent: connexion refusée (HTTP %d %s) — probablement la validation de l'en-tête Host ou la protection CSRF de qBittorrent : désactivez-les dans Options › WebUI, ou ajoutez cet hôte au domaine du serveur", resp.StatusCode, text)
	case resp.StatusCode != 200:
		return fmt.Errorf("qBittorrent: connexion refusée (HTTP %d %s)", resp.StatusCode, text)
	}
	q.loggedIn = true
	return nil
}

// setHost sets the Referer qBittorrent's CSRF check wants. qBittorrent rejects
// a Host header that is not a valid DNS name, such as a Docker service name
// with underscores ("my_qbittorrent"), with HTTP 401 before checking the
// credentials. For such names the request still connects by name but presents
// the resolved IP as Host and Referer.
func (q *QBit) setHost(ctx context.Context, req *http.Request) {
	ref := *q.base
	if name := q.base.Hostname(); !validHostname(name) {
		if addrs, err := net.DefaultResolver.LookupIPAddr(ctx, name); err == nil && len(addrs) > 0 {
			ip := addrs[0].IP.String()
			if port := q.base.Port(); port != "" {
				ref.Host = net.JoinHostPort(ip, port)
			} else if strings.Contains(ip, ":") {
				ref.Host = "[" + ip + "]"
			} else {
				ref.Host = ip
			}
			req.Host = ref.Host
		}
	}
	req.Header.Set("Referer", ref.String())
}

// validHostname reports whether name is an IP address or a hostname made of
// letters, digits, hyphens and dots only.
func validHostname(name string) bool {
	if net.ParseIP(name) != nil {
		return true
	}
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// do sends a request, logging in first or again when the session expired.
func (q *QBit) do(ctx context.Context, method, p string, body func() (io.Reader, string)) ([]byte, int, error) {
	for attempt := range 2 {
		q.mu.Lock()
		if !q.loggedIn {
			if err := q.login(ctx); err != nil {
				q.mu.Unlock()
				return nil, 0, err
			}
		}
		q.mu.Unlock()
		var rd io.Reader
		ctype := ""
		if body != nil {
			rd, ctype = body()
		}
		req, err := http.NewRequestWithContext(ctx, method, q.url(p), rd)
		if err != nil {
			return nil, 0, err
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		q.setHost(ctx, req)
		resp, err := q.http.Do(req)
		if err != nil {
			return nil, 0, err
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if resp.StatusCode == 403 && attempt == 0 {
			q.mu.Lock()
			q.loggedIn = false
			q.mu.Unlock()
			continue
		}
		if resp.StatusCode >= 400 {
			return data, resp.StatusCode, fmt.Errorf("qBittorrent %s: HTTP %d %s", p, resp.StatusCode, strings.TrimSpace(string(data)))
		}
		return data, resp.StatusCode, nil
	}
	return nil, 403, errors.New("qBittorrent: accès refusé")
}

func (q *QBit) get(ctx context.Context, p string, params url.Values, into any) error {
	if len(params) > 0 {
		p += "?" + params.Encode()
	}
	data, _, err := q.do(ctx, http.MethodGet, p, nil)
	if err != nil {
		return err
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(data, into)
}

func (q *QBit) post(ctx context.Context, p string, form url.Values) error {
	_, _, err := q.do(ctx, http.MethodPost, p, func() (io.Reader, string) {
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	})
	return err
}

func (q *QBit) Version(ctx context.Context) (string, error) {
	data, _, err := q.do(ctx, http.MethodGet, "app/version", nil)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(data))
	q.mu.Lock()
	if strings.HasPrefix(strings.TrimPrefix(v, "v"), "4.") {
		q.v5 = -1
	} else {
		q.v5 = 1
	}
	q.mu.Unlock()
	return "qBittorrent " + v, nil
}

type qbTorrent struct {
	Hash       string  `json:"hash"`
	Name       string  `json:"name"`
	SavePath   string  `json:"save_path"`
	State      string  `json:"state"`
	Progress   float64 `json:"progress"`
	Size       int64   `json:"size"`
	TotalSize  int64   `json:"total_size"`
	Tags       string  `json:"tags"`
	Category   string  `json:"category"`
	Tracker    string  `json:"tracker"`
	Ratio      float64 `json:"ratio"`
	UpSpeed    int64   `json:"upspeed"`
	DlSpeed    int64   `json:"dlspeed"`
	Uploaded   int64   `json:"uploaded"`
	NumSeeds   int     `json:"num_seeds"`
	NumLeechs  int     `json:"num_leechs"`
	AddedOn    int64   `json:"added_on"`
	InfohashV1 string  `json:"infohash_v1"`
}

func qbState(s string) string {
	switch {
	case strings.HasPrefix(s, "checking"), s == "moving", s == "allocating":
		return StateChecking
	case strings.HasPrefix(s, "paused"), strings.HasPrefix(s, "stopped"):
		return StatePaused
	case s == "uploading", s == "stalledUP", s == "forcedUP":
		return StateSeeding
	case strings.HasPrefix(s, "queued"):
		return StateQueued
	case s == "error":
		return StateError
	case s == "missingFiles":
		return StateMissing
	}
	return StateDownloading
}

func (x qbTorrent) torrent() Torrent {
	t := Torrent{Hash: strings.ToLower(x.Hash), Name: x.Name, SavePath: x.SavePath, RawState: x.State, State: qbState(x.State),
		Progress: x.Progress, Size: x.TotalSize, Category: x.Category, Tracker: trackerHost(x.Tracker), Ratio: x.Ratio,
		UpSpeed: x.UpSpeed, DlSpeed: x.DlSpeed, Uploaded: x.Uploaded, Seeds: x.NumSeeds, Peers: x.NumLeechs, AddedOn: x.AddedOn}
	if x.InfohashV1 != "" {
		t.Hash = strings.ToLower(x.InfohashV1)
	}
	if t.Size == 0 {
		t.Size = x.Size
	}
	for tag := range strings.SplitSeq(x.Tags, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			t.Tags = append(t.Tags, tag)
		}
	}
	return t
}

func (q *QBit) Torrents(ctx context.Context) ([]Torrent, error) {
	var list []qbTorrent
	if err := q.get(ctx, "torrents/info", nil, &list); err != nil {
		return nil, err
	}
	out := make([]Torrent, len(list))
	for i, x := range list {
		out[i] = x.torrent()
	}
	return out, nil
}

func (q *QBit) Torrent(ctx context.Context, hash string) (*Torrent, error) {
	var list []qbTorrent
	if err := q.get(ctx, "torrents/info", url.Values{"hashes": {hash}}, &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	t := list[0].torrent()
	return &t, nil
}

func (q *QBit) Files(ctx context.Context, hash string) ([]File, error) {
	var list []struct {
		Index    *int   `json:"index"`
		Name     string `json:"name"`
		Size     int64  `json:"size"`
		Priority int    `json:"priority"`
	}
	if err := q.get(ctx, "torrents/files", url.Values{"hash": {hash}}, &list); err != nil {
		return nil, err
	}
	out := make([]File, len(list))
	for i, f := range list {
		idx := i
		if f.Index != nil {
			idx = *f.Index
		}
		out[i] = File{Index: idx, Path: f.Name, Size: f.Size, Priority: f.Priority}
	}
	return out, nil
}

func (q *QBit) Trackers(ctx context.Context, hash string) ([]string, error) {
	var list []struct {
		URL string `json:"url"`
	}
	if err := q.get(ctx, "torrents/trackers", url.Values{"hash": {hash}}, &list); err != nil {
		return nil, err
	}
	var out []string
	for _, t := range list {
		if h := trackerHost(t.URL); h != "" && !strings.HasPrefix(t.URL, "** [") {
			out = append(out, h)
		}
	}
	return out, nil
}

func (q *QBit) Add(ctx context.Context, data []byte, opt AddOptions) error {
	paused := strconv.FormatBool(opt.Paused)
	body, _, err := q.do(ctx, http.MethodPost, "torrents/add", func() (io.Reader, string) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		fw, _ := w.CreateFormFile("torrents", "file.torrent")
		fw.Write(data)
		fields := map[string]string{
			"paused": paused, "stopped": paused, "skip_checking": "false",
			"autoTMM": "false", "contentLayout": "Original", "root_folder": "true",
		}
		if len(opt.Tags) > 0 {
			fields["tags"] = strings.Join(opt.Tags, ",")
		}
		if opt.Category != "" {
			fields["category"] = opt.Category
		}
		if opt.SavePath != "" {
			fields["savepath"] = opt.SavePath
		}
		for k, v := range fields {
			w.WriteField(k, v)
		}
		w.Close()
		return &b, w.FormDataContentType()
	})
	if err != nil {
		if strings.Contains(err.Error(), "409") {
			return ErrAlreadyPresent
		}
		return err
	}
	if strings.TrimSpace(string(body)) == "Fails." {
		return ErrAlreadyPresent
	}
	return nil
}

func (q *QBit) Rename(ctx context.Context, hash, oldPath, newPath string) error {
	return q.post(ctx, "torrents/renameFile", url.Values{"hash": {hash}, "oldPath": {oldPath}, "newPath": {newPath}})
}

func (q *QBit) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	if len(indexes) == 0 {
		return nil
	}
	ids := make([]string, len(indexes))
	for i, n := range indexes {
		ids[i] = strconv.Itoa(n)
	}
	return q.post(ctx, "torrents/filePrio", url.Values{"hash": {hash}, "id": {strings.Join(ids, "|")}, "priority": {"0"}})
}

func (q *QBit) Recheck(ctx context.Context, hash string) error {
	return q.post(ctx, "torrents/recheck", url.Values{"hashes": {hash}})
}

func (q *QBit) startStop(ctx context.Context, hash string, start bool) error {
	q.mu.Lock()
	v5 := q.v5
	q.mu.Unlock()
	if v5 == 0 {
		if _, err := q.Version(ctx); err != nil {
			return err
		}
		q.mu.Lock()
		v5 = q.v5
		q.mu.Unlock()
	}
	ep := map[bool]map[bool]string{true: {true: "torrents/start", false: "torrents/stop"}, false: {true: "torrents/resume", false: "torrents/pause"}}[v5 > 0][start]
	return q.post(ctx, ep, url.Values{"hashes": {hash}})
}

func (q *QBit) Start(ctx context.Context, hash string) error { return q.startStop(ctx, hash, true) }
func (q *QBit) Stop(ctx context.Context, hash string) error  { return q.startStop(ctx, hash, false) }

func (q *QBit) Remove(ctx context.Context, hash string) error {
	return q.post(ctx, "torrents/delete", url.Values{"hashes": {hash}, "deleteFiles": {"false"}})
}

func (q *QBit) Pieces(ctx context.Context, hash string) ([]bool, error) {
	var states []int
	if err := q.get(ctx, "torrents/pieceStates", url.Values{"hash": {hash}}, &states); err != nil {
		return nil, err
	}
	out := make([]bool, len(states))
	for i, s := range states {
		out[i] = s == 2
	}
	return out, nil
}
