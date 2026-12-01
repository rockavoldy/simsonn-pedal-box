//go:build !production || debug

package main

// debugEnabled turns on the Debug panel, raw USB commands, the trace viewer,
// diagnostic export and the --debug log flag. It is on for development builds
// and for release builds compiled with the extra `debug` tag.
const debugEnabled = true
