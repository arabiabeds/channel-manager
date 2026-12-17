// Package web holds the admin interface's build output. The React app in src/
// is built by `npm run build` into dist/, which is embedded into the binary
// and served by internal/admin (SPA fallback to index.html for non-/api
// paths). A placeholder dist/index.html is kept in the tree so `go build ./...`
// works before the interface has been built.
package web

import "embed"

// Dist is the built interface. Paths are rooted at "dist/".
//
//go:embed all:dist
var Dist embed.FS
