// Package migrations embeds the history database's goose migrations.
package migrations

import "embed"

// FS holds the SQL migrations, applied in file name order.
//
//go:embed *.sql
var FS embed.FS
