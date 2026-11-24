//go:build !production

package main

import (
	"io/fs"
	"testing/fstest"
)

// assets keeps `go test ./...` and plain `go build .` working before the
// frontend has been built. Production builds use assets_production.go.
var assets fs.FS = fstest.MapFS{
	"index.html": &fstest.MapFile{Data: []byte(`<!doctype html>
<html><head><meta charset="utf-8"><title>SIMSONN Pedal Box</title></head>
<body style="background:#0b0e14;color:#e8edf7;font-family:system-ui;padding:40px">
<h1>SIMSONN Pedal Box</h1>
<p>This development binary was built without the frontend bundle.</p>
<p>Run <code>wails3 build</code> (or <code>npm run build</code> in frontend/ and then
<code>go build -tags production .</code>) to embed the real UI.</p>
</body></html>`)},
}
