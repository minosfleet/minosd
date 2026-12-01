//go:build !webui

package web

import "embed"

// Without the tag webui the binary carries a single page that says the
// interface was not built into it, so that "go build ./..." works on a
// fresh clone without Node. The release, the image and make build pass the
// tag; their checks fail on a binary that holds this page.
//
//go:embed notbuilt
var embedded embed.FS

const (
	embeddedRoot = "notbuilt"
	built        = false
)
