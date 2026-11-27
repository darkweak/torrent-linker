package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"torrentlinker/internal/engine"
	"torrentlinker/internal/store"
)

func TestPasswordHash(t *testing.T) {
	h, err := hashPassword("correct horse")
	if err != nil || !checkPassword(h, "correct horse") || checkPassword(h, "wrong") || checkPassword("garbage", "x") {
		t.Fatal("password hashing")
	}
}

func server(t *testing.T, cfg Config) *httptest.Server {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "tl.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(st, dir, log)
	ctx, cancel := context.WithCancel(context.Background())
	eng.Start(ctx)
	t.Cleanup(func() { cancel(); eng.Stop() })
	srv := httptest.NewServer(New(cfg, st, eng, log).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, c *http.Client, method, url, body string, csrf bool) (int, string) {
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if csrf {
		req.Header.Set("X-TL", "1")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAuthFlow(t *testing.T) {
	srv := server(t, Config{})
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if code, body := do(t, c, "GET", srv.URL+"/api/session", "", false); code != 200 || !strings.Contains(body, `"needs_setup":true`) {
		t.Fatalf("session: %d %s", code, body)
	}
	if code, _ := do(t, c, "GET", srv.URL+"/api/dashboard", "", false); code != 401 {
		t.Fatalf("dashboard without login: %d", code)
	}
	if code, _ := do(t, c, "POST", srv.URL+"/api/setup", `{"password":"long-enough"}`, false); code != 403 {
		t.Fatalf("missing CSRF header must be refused: %d", code)
	}
	if code, _ := do(t, c, "POST", srv.URL+"/api/setup", `{"password":"short"}`, true); code != 400 {
		t.Fatalf("short password: %d", code)
	}
	if code, _ := do(t, c, "POST", srv.URL+"/api/setup", `{"password":"long-enough"}`, true); code != 200 {
		t.Fatalf("setup: %d", code)
	}
	if code, _ := do(t, c, "POST", srv.URL+"/api/setup", `{"password":"another-one"}`, true); code != 409 {
		t.Fatalf("second setup must fail: %d", code)
	}
	if code, body := do(t, c, "GET", srv.URL+"/api/dashboard", "", false); code != 200 || !strings.Contains(body, `"items"`) {
		t.Fatalf("dashboard: %d %s", code, body)
	}
	// a fresh browser must log in
	c2 := &http.Client{}
	if code, _ := do(t, c2, "POST", srv.URL+"/api/login", `{"password":"nope"}`, true); code != 401 {
		t.Fatalf("bad password: %d", code)
	}
	// secrets are never sent back
	do(t, c, "POST", srv.URL+"/api/indexers", `{"name":"x","url":"https://ix.example/api","apikey":"SECRET","enabled":false}`, true)
	if _, body := do(t, c, "GET", srv.URL+"/api/indexers", "", false); strings.Contains(body, "SECRET") {
		t.Fatal("API key leaked")
	}
	// UI is served
	if code, body := do(t, c2, "GET", srv.URL+"/", "", false); code != 200 || !strings.Contains(body, "TorrentLinker") {
		t.Fatalf("index: %d", code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h, _ := hashPassword("good-password")
	srv := server(t, Config{PasswordHash: h})
	c := &http.Client{}
	for range 10 {
		do(t, c, "POST", srv.URL+"/api/login", `{"password":"bad"}`, true)
	}
	if code, _ := do(t, c, "POST", srv.URL+"/api/login", `{"password":"good-password"}`, true); code != 429 {
		t.Fatalf("expected rate limit, got %d", code)
	}
}

func TestRootPath(t *testing.T) {
	srv := server(t, Config{RootPath: "/tl", NoAuth: true})
	c := &http.Client{}
	if code, _ := do(t, c, "GET", srv.URL+"/tl/api/dashboard", "", false); code != 200 {
		t.Fatalf("prefixed API: %d", code)
	}
	if code, _ := do(t, c, "GET", srv.URL+"/healthz", "", false); code != 200 {
		t.Fatalf("healthz: %d", code)
	}
}
