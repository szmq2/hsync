// Package migrations embeds the SQLite schema migrations so the server binary
// can initialize a data directory without shipping .sql files alongside it.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
