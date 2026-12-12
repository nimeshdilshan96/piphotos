// Package web embeds the single-page front end.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

// FS serves index.html, app.js and style.css at its root.
var FS, _ = fs.Sub(files, "static")
