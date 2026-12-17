//go:build !ui

// Package web holds the built dashboard. Without the "ui" build tag it is a
// placeholder, so that Go code builds and tests run without Node.
package web

import (
	"io/fs"
	"testing/fstest"
)

// Dist is a page that says the dashboard was left out.
func Dist() fs.FS {
	return fstest.MapFS{"index.html": {Data: []byte("This build has no dashboard. Run make ui and build with -tags ui.\n")}}
}
