// Package testutil builds .torrent files for tests.
package testutil

import (
	"crypto/rand"
	"crypto/sha1"
	"strings"

	"torrentlinker/internal/bencode"
)

// Random returns n random bytes.
func Random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// Torrent builds a private multi-file torrent. files: path inside the torrent
// (without the root name) -> content, in the given order.
func Torrent(name string, pieceLen int, announce string, paths []string, contents [][]byte) []byte {
	var all []byte
	var list []any
	for i, p := range paths {
		all = append(all, contents[i]...)
		parts := []any{}
		for s := range strings.SplitSeq(p, "/") {
			parts = append(parts, s)
		}
		list = append(list, bencode.Dict{"length": int64(len(contents[i])), "path": parts})
	}
	var pieces []byte
	for i := 0; i < len(all); i += pieceLen {
		h := sha1.Sum(all[i:min(i+pieceLen, len(all))])
		pieces = append(pieces, h[:]...)
	}
	info := bencode.Dict{"name": name, "piece length": int64(pieceLen), "pieces": string(pieces), "files": list, "private": int64(1)}
	return bencode.Encode(bencode.Dict{"announce": announce, "info": info})
}
