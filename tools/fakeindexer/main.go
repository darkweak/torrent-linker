// fakeindexer creates a demo library and serves matching releases over Torznab,
// to try TorrentLinker-NG without a real tracker.
//
//	go run ./tools/fakeindexer -library /tmp/demo/library -listen 127.0.0.1:9117
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"torrentlinker/internal/testutil"
)

func main() {
	lib := flag.String("library", "/tmp/demo/library", "demo library to create")
	listen := flag.String("listen", "127.0.0.1:9117", "listen address")
	key := flag.String("key", "demo", "API key")
	flag.Parse()

	ix := testutil.NewFakeIndexer(*key)
	ix.Close() // we serve it ourselves on a fixed address
	ix.BaseURL = "http://" + *listen
	announce := "https://tracker.demo.test/announce/passkey"
	write := func(rel string, data []byte) {
		p := filepath.Join(*lib, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	type rel struct {
		local    string
		title    string
		files    []string
		keywords []string
		imdb     string
		wrong    bool
		extra    int
	}
	releases := []rel{
		{local: "Films/Blade Runner (1982)/Blade Runner 1982.mkv", title: "Blade.Runner.1982.Final.Cut.1080p.BluRay.x264-GRP", files: []string{"blade.runner.1982.1080p-grp.mkv"}, keywords: []string{"blade runner"}},
		{local: "Films/Alien (1979)/Alien.1979.mkv", title: "Alien.1979.REMASTERED.1080p.BluRay-TEAM", files: []string{"Alien.1979.mkv"}, keywords: []string{"alien"}},
		{local: "Films/Le Fabuleux Destin d'Amélie Poulain (2001).mkv", title: "Amelie.2001.FRENCH.1080p.WEB-DL", files: []string{"Amelie.2001.FRENCH.1080p.WEB-DL.mkv"}, keywords: []string{"amélie", "amelie"}},
		{local: "Films/Heat (1995)/Heat.1995.mkv", title: "Heat.1995.1080p.BluRay-FAKE", files: []string{"heat.mkv"}, keywords: []string{"heat"}, wrong: true},
		{local: "Films/Inception (2010)/Inception.2010.mkv", title: "Inception.2010.MULTi.2160p", files: []string{"Inception.2010.mkv"}, keywords: []string{"inception"}, extra: 1},
	}
	os.MkdirAll(filepath.Join(*lib, "Films", "Sans Correspondance (2020)"), 0o755)
	write("Films/Sans Correspondance (2020)/film.mkv", testutil.Random(250_000))
	for _, r := range releases {
		data := testutil.Random(400_000 + len(r.title)*1000)
		write(r.local, data)
		content := [][]byte{data}
		if r.wrong {
			content = [][]byte{testutil.Random(len(data))}
		}
		files := r.files
		if r.extra > 0 {
			files = append(files, "Bonus/making-of.mkv")
			content = append(content, testutil.Random(150_000))
		}
		var total int64
		for _, c := range content {
			total += int64(len(c))
		}
		ix.Add(testutil.FakeTorrent{Title: r.title, Keywords: r.keywords, IMDb: r.imdb, Size: total,
			Data: testutil.Torrent(r.title, 32768, announce, files, content)})
	}
	drafts := 0
	srv := &http.Server{Addr: *listen, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, strings.ReplaceAll(r.URL.String(), *key, "***"))
		// a minimal C411 API: category options and drafts (Bearer key)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api" {
			if r.Header.Get("Authorization") != "Bearer "+*key {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/options"):
				w.Write([]byte(demoOptions))
			case r.URL.Path == "/api/user/drafts" && r.Method == http.MethodPost:
				drafts++
				log.Printf("brouillon reçu (%d octets)", r.ContentLength)
				fmt.Fprintf(w, `{"data":{"id":%d}}`, 1000+drafts)
			case r.URL.Path == "/api/torrents/by-tmdb":
				w.Write([]byte(`{"data":[]}`))
			default:
				w.WriteHeader(404)
			}
			return
		}
		ix.Config.Handler.ServeHTTP(w, r)
	})}
	fmt.Printf("Torznab: http://%s/api  clé: %s  bibliothèque: %s\n", *listen, *key, *lib)
	log.Fatal(srv.ListenAndServe())
}

const demoOptions = `{"data":[
 {"id":1,"name":"Langue","isRequired":true,"allowsMultiple":false,"values":[{"id":10,"value":"Français (VFF)"},{"id":11,"value":"Québécois (VFQ)"},{"id":12,"value":"MULTI"},{"id":13,"value":"VOSTFR"}]},
 {"id":2,"name":"Qualité","isRequired":false,"allowsMultiple":false,"values":[{"id":20,"value":"2160p (4K)"},{"id":21,"value":"1080p (Full HD)"},{"id":22,"value":"720p (HD)"},{"id":23,"value":"SD"}]},
 {"id":3,"name":"Genre","isRequired":false,"allowsMultiple":true,"values":[{"id":30,"value":"Action"},{"id":31,"value":"Comédie"},{"id":32,"value":"Drame"},{"id":33,"value":"Documentaire"}]},
 {"id":4,"name":"Format","isRequired":false,"allowsMultiple":true,"values":[{"id":40,"value":"EPUB"},{"id":41,"value":"PDF"},{"id":42,"value":"MP3"},{"id":43,"value":"FLAC"}]}]}`
