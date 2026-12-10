// Package migrations embeds the goose SQL migrations so the binary can
// migrate its own database (`channel-manager migrate`).
package migrations

import "embed"

// FS holds every NNNN_*.sql migration file.
//
//go:embed *.sql
var FS embed.FS
