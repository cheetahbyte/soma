// Package web embeds the dashboard built by Vite.
package web

import (
	"embed"
	"io/fs"
)

// dist/.gitkeep lets Go compile Soma before the first web build.
//
//go:embed all:dist
var dist embed.FS

// App returns the dashboard files, or an empty filesystem before the first build.
func App() fs.FS {
	app, _ := fs.Sub(dist, "dist/app")
	return app
}
