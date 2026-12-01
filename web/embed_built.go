//go:build webui

package web

import "embed"

// The production build of the interface (make web-build writes dist/). A
// build with the tag webui fails to compile while dist/ is missing, which
// is what the release, the image and make build want: they build the
// interface first. Files whose names start with "." or "_" are left out, so
// Vite's manifest (dist/.vite/) is not served; a test of this package
// checks that nothing else is left out.
//
//go:embed dist
var embedded embed.FS

const (
	embeddedRoot = "dist"
	built        = true
)
