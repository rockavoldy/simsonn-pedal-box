package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStartDebugLog verifies that opt-in logging writes both destinations only
// under the per-run folder. The app never calls startDebugLog without --debug.
func TestStartDebugLog(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Setenv("LOCALAPPDATA", filepath.Join(tmp, "localappdata"))

	oldOut := log.Writer()
	oldFlags := log.Flags()
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	dbg, err := startDebugLog()
	if err != nil {
		t.Fatalf("startDebugLog: %v", err)
	}
	log.Printf("test marker %d", 42)
	dbg.Close()

	if !strings.HasPrefix(dbg.dir, tmp) {
		t.Fatalf("debug dir escaped temp root: %s", dbg.dir)
	}
	if filepath.Dir(dbg.tracePath) != dbg.dir || filepath.Base(dbg.tracePath) != "trace.jsonl" {
		t.Fatalf("unexpected trace path: %s", dbg.tracePath)
	}

	data, err := os.ReadFile(filepath.Join(dbg.dir, "debug.log"))
	if err != nil {
		t.Fatalf("read debug.log: %v", err)
	}
	for _, want := range []string{"debug log started", "test marker 42", "debug log stopped"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("debug.log missing %q:\n%s", want, data)
		}
	}

	// The trace file is created by the pedal session on connect, not here.
	if _, err := os.Stat(dbg.tracePath); !os.IsNotExist(err) {
		t.Fatalf("trace.jsonl should not exist before connecting: %v", err)
	}
}
