//go:build production && !debug

package main

// debugEnabled is false in release builds: the Debug panel is hidden and the
// debug-only service calls are rejected. Build with `-tags production,debug`
// for a troubleshooting build.
const debugEnabled = false
