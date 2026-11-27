package torznab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Discovered is an indexer found in Prowlarr or Jackett.
type Discovered struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	APIKey string `json:"-"`
}

// ImportProwlarr lists Prowlarr's enabled torrent indexers as Torznab endpoints.
func ImportProwlarr(ctx context.Context, base, key string) ([]Discovered, error) {
	base = strings.TrimRight(base, "/")
	var list []struct {
		ID       int    `json:"id"`
		Name     string `json:"name"`
		Enable   bool   `json:"enable"`
		Protocol string `json:"protocol"`
	}
	if err := getJSON(ctx, base+"/api/v1/indexer", map[string]string{"X-Api-Key": key}, &list); err != nil {
		return nil, err
	}
	var out []Discovered
	for _, ix := range list {
		if ix.Enable && ix.Protocol == "torrent" {
			out = append(out, Discovered{Name: ix.Name, URL: fmt.Sprintf("%s/%d/api", base, ix.ID), APIKey: key})
		}
	}
	return out, nil
}

// ImportJackett lists Jackett's configured indexers.
func ImportJackett(ctx context.Context, base, key string) ([]Discovered, error) {
	base = strings.TrimRight(base, "/")
	var list []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	u := base + "/api/v2.0/indexers?configured=true&apikey=" + url.QueryEscape(key)
	if err := getJSON(ctx, u, nil, &list); err != nil {
		return nil, err
	}
	var out []Discovered
	for _, ix := range list {
		out = append(out, Discovered{Name: ix.Name, URL: fmt.Sprintf("%s/api/v2.0/indexers/%s/results/torznab/api", base, ix.ID), APIKey: key})
	}
	return out, nil
}

func getJSON(ctx context.Context, u string, headers map[string]string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return ErrKeyRefused
	}
	if resp.StatusCode >= 300 {
		return &HTTPError{resp.StatusCode, snippet(body)}
	}
	return json.Unmarshal(body, into)
}
