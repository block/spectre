// Package web serves the SPECTRE server's single-page web frontend.
//
// `bit web` builds it into dist/site, which the binary embeds. A binary built
// without it serves a notice instead.
package web

import (
	"embed"
	"io/fs"
	"net/http"
)

// dist keeps a placeholder, so the package compiles before the frontend is built.
//
//go:embed all:dist
var dist embed.FS //nolint:gochecknoglobals // go:embed only fills package variables.

// Handler serves the frontend's files.
func Handler() http.Handler {
	site, err := fs.Sub(dist, "dist/site")
	if err == nil {
		_, err = fs.Stat(site, "index.html")
	}
	if err != nil {
		return http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			http.Error(writer, "This spectre binary was built without its web frontend; build it with `bit web`.", http.StatusNotFound)
		})
	}
	return http.FileServerFS(site)
}
