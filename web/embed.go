// Package web holds the built web page.
package web

import (
	"embed"
	"io/fs"
)

// The pattern also matches dist-placeholder, so a fresh clone compiles before
// the page is built. Vite empties dist, so a placeholder inside it would not last.
//
//go:embed all:dist*
var files embed.FS

// Dist returns the built page, or a short notice if it was not built.
func Dist() fs.FS {
	dir := "dist"
	if _, err := fs.Stat(files, "dist/index.html"); err != nil {
		dir = "dist-placeholder"
	}
	sub, err := fs.Sub(files, dir)
	if err != nil {
		panic(err) // only for a bad name
	}
	return sub
}
