// TorrentLinker-NG: reseed and cross-seed local files from Torznab indexers,
// with all work done server-side.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"torrentlinker/internal/engine"
	"torrentlinker/internal/store"
	"torrentlinker/internal/web"
)

var version = "dev"

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(healthcheck())
		case "version", "--version":
			fmt.Println("torrentlinker", version)
			return
		case "hash-password":
			// for TL_WEB_PASSWORD_HASH: avoids keeping the clear password in compose files
			if len(os.Args) < 3 {
				fmt.Fprintln(os.Stderr, "usage: torrentlinker hash-password <mot de passe>")
				os.Exit(2)
			}
			h, err := webHash(os.Args[2])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println(h)
			return
		}
	}
	level := slog.LevelInfo
	if env("TL_LOG_LEVEL", "") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	configDir := env("TL_CONFIG_DIR", "/config")
	backupDir := filepath.Join(configDir, "backups")
	st, err := store.Open(filepath.Join(configDir, "torrentlinker.db"))
	if err != nil {
		log.Error("base de données", "err", err)
		if list, _ := store.Backups(backupDir); len(list) > 0 {
			log.Error("restaurez la dernière sauvegarde : arrêtez le conteneur, supprimez torrentlinker.db, -wal et -shm, puis copiez la sauvegarde en torrentlinker.db", "sauvegarde", list[0])
		}
		os.Exit(1)
	}
	defer st.Close()

	cfg := web.Config{
		NoAuth:       env("TL_AUTH", "") == "none",
		SecureCookie: env("TL_SECURE_COOKIE", "0") == "1",
		RootPath:     env("TL_ROOT_PATH", ""),
		Version:      version,
	}
	pw := os.Getenv("TL_WEB_PASSWORD")
	if f := env("TL_WEB_PASSWORD_FILE", ""); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			log.Error("TL_WEB_PASSWORD_FILE illisible", "err", err)
			os.Exit(1)
		}
		pw = strings.TrimRight(string(b), "\r\n")
	}
	switch {
	case env("TL_WEB_PASSWORD_HASH", "") != "":
		cfg.PasswordHash = env("TL_WEB_PASSWORD_HASH", "")
	case pw != "":
		if cfg.PasswordHash, err = webHash(pw); err != nil {
			log.Error("mot de passe", "err", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	eng := engine.New(st, configDir, log)
	eng.Start(ctx)

	if keep, err := strconv.Atoi(env("TL_BACKUP_KEEP", "7")); err != nil || keep < 0 {
		log.Error("TL_BACKUP_KEEP invalide", "valeur", os.Getenv("TL_BACKUP_KEEP"))
		os.Exit(1)
	} else if keep > 0 {
		go backupLoop(ctx, st, backupDir, keep, log)
	}

	addr := env("TL_LISTEN", ":"+env("TL_WEB_PORT", "8787"))
	srv := &http.Server{
		Addr:              addr,
		Handler:           web.New(cfg, st, eng, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		log.Info("TorrentLinker-NG démarré", "version", version, "adresse", addr, "config", configDir, "auth", map[bool]string{true: "désactivée", false: "activée"}[cfg.NoAuth])
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serveur HTTP", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	log.Info("arrêt en cours")
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
	eng.Stop()
}

// backupLoop snapshots the database once a day, picking up where the previous
// run left off so frequent restarts do not churn the rotation.
func backupLoop(ctx context.Context, st *store.Store, dir string, keep int, log *slog.Logger) {
	const every = 24 * time.Hour
	wait := time.Until(store.LastBackup(dir).Add(every))
	for {
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		wait = every
		name, err := st.Backup(dir, keep)
		if err != nil {
			log.Error("sauvegarde de la base", "err", err)
			st.Log("error", "Sauvegarde de la base impossible : "+err.Error(), 0)
			wait = time.Hour // retry sooner, without touching existing snapshots
			continue
		}
		log.Info("base sauvegardée", "fichier", name)
	}
}

func healthcheck() int {
	port := env("TL_WEB_PORT", "8787")
	if l := env("TL_LISTEN", ""); l != "" {
		if _, p, err := net.SplitHostPort(l); err == nil {
			port = p
		}
	}
	root := strings.TrimRight(env("TL_ROOT_PATH", ""), "/")
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + root + "/healthz")
	if err != nil {
		resp, err = c.Get("http://127.0.0.1:" + port + "/healthz")
	}
	if err != nil || resp.StatusCode != 200 {
		return 1
	}
	return 0
}

func webHash(pw string) (string, error) { return web.HashPassword(pw) }
