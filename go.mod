module torrentlinker

go 1.27.1

require (
	github.com/ncruces/go-sqlite3 v0.38.1
	golang.org/x/text v0.44.0
)

require (
	github.com/ncruces/go-sqlite3-wasm/v6 v6.7.35401 // indirect
	github.com/ncruces/julianday v1.0.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

// Miroirs GitHub officiels des modules golang.org/x (même code, sources accessibles partout).
replace (
	golang.org/x/sys => github.com/golang/sys v0.50.0
	golang.org/x/text => github.com/golang/text v0.44.0
)
