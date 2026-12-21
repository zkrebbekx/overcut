// Package web embeds the built web app. Run `npm run build` in web/app to
// refresh the dist directory before a release.
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the built app rooted at index.html.
func FS() (fs.FS, error) {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, fmt.Errorf("web: open the built app: %w", err)
	}
	return sub, nil
}
