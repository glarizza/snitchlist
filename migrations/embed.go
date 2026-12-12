// Package migrations embeds the SQL migration files.
package migrations

import "embed"

// FS contains all migration files, named NNNN_name.sql, applied in order.
//
//go:embed *.sql
var FS embed.FS
