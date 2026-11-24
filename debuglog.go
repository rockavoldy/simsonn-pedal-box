package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// debugSession holds the opt-in debug log files for one app run. Nothing is
// created unless the user starts the app with --debug.
type debugSession struct {
	dir       string
	file      *os.File
	tracePath string
}

// startDebugLog creates a timestamped folder under the per-user cache
// directory and redirects the standard logger into it. It also returns the
// path for the USB trace file, which the pedal session writes when connecting.
func startDebugLog() (*debugSession, error) {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "PedalBox", "logs", "session-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}

	path := filepath.Join(dir, "debug.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	// The file comes first so a dead stderr handle on a GUI build cannot stop
	// the log record from reaching disk.
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	log.Printf("debug log started: version=%s os=%s arch=%s pid=%d", version, runtime.GOOS, runtime.GOARCH, os.Getpid())

	return &debugSession{
		dir:       dir,
		file:      f,
		tracePath: filepath.Join(dir, "trace.jsonl"),
	}, nil
}

// Close flushes the log file. Callers should defer it after startDebugLog.
func (d *debugSession) Close() {
	if d == nil {
		return
	}
	log.Printf("debug log stopped")
	_ = d.file.Close()
}

// DebugLogDir returns the active debug folder, or "" when logging is off.
func (d *debugSession) DebugLogDir() string {
	if d == nil {
		return ""
	}
	return d.dir
}
