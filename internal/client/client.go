// Package client drives torrent clients (qBittorrent, Transmission, Deluge)
// behind one interface. Paths exchanged here are in the client's own view;
// Mapper converts them to and from this app's view.
package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// Normalised states.
const (
	StateChecking    = "checking"
	StatePaused      = "paused"
	StateSeeding     = "seeding"
	StateDownloading = "downloading"
	StateQueued      = "queued"
	StateError       = "error"
	StateMissing     = "missing"
)

type Torrent struct {
	Hash     string   `json:"hash"`
	Name     string   `json:"name"`
	SavePath string   `json:"save_path"` // client view
	State    string   `json:"state"`
	RawState string   `json:"raw_state"`
	Progress float64  `json:"progress"` // 0..1, of wanted data
	Size     int64    `json:"size"`
	Tags     []string `json:"tags"`
	Category string   `json:"category"`
	Tracker  string   `json:"tracker"` // host of the current tracker, may be empty
	Ratio    float64  `json:"ratio"`
	UpSpeed  int64    `json:"up_speed"`
	DlSpeed  int64    `json:"dl_speed"`
	Uploaded int64    `json:"uploaded"`
	Seeds    int      `json:"seeds"`
	Peers    int      `json:"peers"`
	AddedOn  int64    `json:"added_on"`
	Error    string   `json:"error,omitempty"`
	Client   string   `json:"client"` // filled by the engine
	ClientID int64    `json:"client_id"`
}

func (t Torrent) HasTag(tag string) bool {
	return slices.Contains(t.Tags, tag)
}

type File struct {
	Index    int    `json:"index"`
	Path     string `json:"path"` // relative to the save path, forward slashes
	Size     int64  `json:"size"`
	Priority int    `json:"priority"` // 0 = skipped
}

type AddOptions struct {
	SavePath string // client view
	Paused   bool
	Tags     []string
	Category string
}

type Client interface {
	Kind() string
	Version(ctx context.Context) (string, error)
	Torrents(ctx context.Context) ([]Torrent, error)
	// Torrent returns nil, nil when the client does not have it.
	Torrent(ctx context.Context, hash string) (*Torrent, error)
	Files(ctx context.Context, hash string) ([]File, error)
	Trackers(ctx context.Context, hash string) ([]string, error)
	Add(ctx context.Context, data []byte, opt AddOptions) error
	// CanRename: renaming a torrent file to any other relative path is supported.
	CanRename() bool
	Rename(ctx context.Context, hash, oldPath, newPath string) error
	SkipFiles(ctx context.Context, hash string, indexes []int) error
	Recheck(ctx context.Context, hash string) error
	Start(ctx context.Context, hash string) error
	Stop(ctx context.Context, hash string) error
	// Remove never deletes data.
	Remove(ctx context.Context, hash string) error
	// Pieces reports which pieces are verified; nil, nil when unsupported.
	Pieces(ctx context.Context, hash string) ([]bool, error)
}

type Config struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // qbittorrent | transmission | deluge
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
}

var ErrAlreadyPresent = errors.New("ce torrent est déjà dans le client")

func New(cfg Config) (Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("adresse du client invalide: %q", cfg.URL)
	}
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Timeout: 60 * time.Second, Jar: jar}
	switch cfg.Kind {
	case "qbittorrent":
		return &QBit{base: u, user: cfg.Username, pass: cfg.Password, http: hc}, nil
	case "transmission":
		if u.Path == "" {
			u.Path = "/transmission/rpc"
		}
		return &Transmission{endpoint: u.String(), user: cfg.Username, pass: cfg.Password, http: hc}, nil
	case "deluge":
		if !strings.HasSuffix(u.Path, "/json") {
			u.Path = strings.TrimRight(u.Path, "/") + "/json"
		}
		return &Deluge{endpoint: u.String(), pass: cfg.Password, http: hc}, nil
	}
	return nil, fmt.Errorf("client inconnu: %q", cfg.Kind)
}

// Mapping is a path prefix as this app sees it and as the client sees it.
type Mapping struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
}

type Mapper []Mapping

func clean(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return path.Clean(p)
}

func swap(p, from, to string) (string, bool) {
	p, from = clean(p), clean(from)
	if p == from {
		return clean(to), true
	}
	if from == "/" {
		return clean(to + p), true
	}
	if strings.HasPrefix(p, from+"/") {
		return clean(to) + p[len(from):], true
	}
	return "", false
}

// ToClient converts a local path to the client's view (longest prefix wins).
func (m Mapper) ToClient(local string) string {
	best, out := -1, clean(local)
	for _, x := range m {
		if r, ok := swap(local, x.Local, x.Remote); ok && len(x.Local) > best {
			best, out = len(x.Local), r
		}
	}
	return out
}

// ToLocal converts a client path to this app's view.
func (m Mapper) ToLocal(remote string) string {
	best, out := -1, clean(remote)
	for _, x := range m {
		if r, ok := swap(remote, x.Remote, x.Local); ok && len(x.Remote) > best {
			best, out = len(x.Remote), r
		}
	}
	return out
}

// RenamesVisible: the client's file list shows renamed paths (Deluge's does not).
func RenamesVisible(c Client) bool { return c.Kind() != "deluge" }

func trackerHost(u string) string {
	if p, err := url.Parse(u); err == nil {
		return strings.ToLower(p.Hostname())
	}
	return ""
}
