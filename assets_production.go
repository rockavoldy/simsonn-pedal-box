//go:build production

package main

import (
	"embed"
	"io/fs"
)

//go:embed all:frontend/dist
var distFS embed.FS

// assets is the built frontend, embedded by `wails3 build`.
var assets fs.FS = distFS
