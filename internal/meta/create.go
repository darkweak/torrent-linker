package meta

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"torrentlinker/internal/bencode"
)

// NewFile is a file of a torrent to create: its path in the torrent (release
// name first) and where its data is on disk.
type NewFile struct {
	TorrentPath string
	Local       string // absolute path
	Size        int64
}

// C411PieceLength follows c411's table: <1 Go 1 Mio, <2 Go 2 Mio, <3 Go 4 Mio, <8 Go 8 Mio, else 16 Mio.
func C411PieceLength(total int64) int64 {
	const gb, mib = 1_000_000_000, 1 << 20
	for _, row := range [][2]int64{{1 * gb, 1}, {2 * gb, 2}, {3 * gb, 4}, {8 * gb, 8}} {
		if total < row[0] {
			return row[1] * mib
		}
	}
	return 16 * mib
}

var ErrStopped = errors.New("création du torrent interrompue")

// Create hashes the files into a private v1 torrent. `source` is set in the
// info dictionary (c411 adds "C411" on publication: including it keeps the hash).
func Create(files []NewFile, announces []string, source string, progress func(done, total int64), stop <-chan struct{}) ([]byte, error) {
	if len(files) == 0 {
		return nil, errors.New("aucun fichier")
	}
	if len(announces) == 0 || announces[0] == "" {
		return nil, errors.New("adresse d'annonce manquante")
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	length := C411PieceLength(total)
	h := sha1.New()
	var pieces []byte
	var filled, done int64
	buf := make([]byte, 4<<20)
	for _, f := range files {
		fh, err := os.Open(f.Local)
		if err != nil {
			return nil, err
		}
		var read int64
		for {
			select {
			case <-stop:
				fh.Close()
				return nil, ErrStopped
			default:
			}
			n, err := fh.Read(buf)
			chunk := buf[:n]
			read += int64(n)
			done += int64(n)
			for len(chunk) > 0 {
				take := min(int64(len(chunk)), length-filled)
				h.Write(chunk[:take])
				filled += take
				chunk = chunk[take:]
				if filled == length {
					pieces = h.Sum(pieces)
					h.Reset()
					filled = 0
				}
			}
			if progress != nil && n > 0 {
				progress(done, total)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				fh.Close()
				return nil, err
			}
		}
		fh.Close()
		if read != f.Size {
			return nil, fmt.Errorf("%s a changé de taille pendant la lecture", f.TorrentPath)
		}
	}
	if filled > 0 {
		pieces = h.Sum(pieces)
	}
	name, _, _ := strings.Cut(files[0].TorrentPath, "/")
	info := bencode.Dict{"name": name, "piece length": length, "pieces": string(pieces), "private": int64(1)}
	if source != "" {
		info["source"] = source
	}
	if len(files) == 1 && !strings.Contains(files[0].TorrentPath, "/") {
		info["length"] = files[0].Size
	} else {
		list := []any{}
		for _, f := range files {
			parts := strings.Split(f.TorrentPath, "/")
			if parts[0] != name {
				return nil, errors.New("tous les fichiers doivent être sous le même dossier racine")
			}
			path := []any{}
			for _, p := range parts[1:] {
				path = append(path, p)
			}
			list = append(list, bencode.Dict{"length": f.Size, "path": path})
		}
		info["files"] = list
	}
	root := bencode.Dict{"announce": announces[0], "created by": "TorrentLinker-NG", "creation date": time.Now().Unix(), "info": info}
	if len(announces) > 1 {
		tiers := []any{}
		for _, a := range announces {
			tiers = append(tiers, []any{a})
		}
		root["announce-list"] = tiers
	}
	return bencode.Encode(root), nil
}
