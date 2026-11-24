package pedal

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

const traceRingSize = 5000

// TraceRecord is one direction of one USB report.
type TraceRecord struct {
	Time   time.Time `json:"time"`
	Dir    string    `json:"dir"`
	Report uint8     `json:"report"`
	Cmd    string    `json:"cmd,omitempty"`
	Seq    *byte     `json:"seq,omitempty"`
	Len    int       `json:"len"`
	Hex    string    `json:"hex"`
	Note   string    `json:"note,omitempty"`
}

// Trace keeps the last N reports in memory and optionally appends JSONL to a file.
type Trace struct {
	mu     sync.Mutex
	ring   [traceRingSize]TraceRecord
	next   int
	count  int
	file   *os.File
	writer io.Writer
}

func NewTrace() *Trace { return &Trace{} }

func (t *Trace) SetFile(path string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		_ = t.file.Close()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	t.file = f
	t.writer = f
	return nil
}

func (t *Trace) SetWriter(w io.Writer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.writer = w
}

func (t *Trace) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		err := t.file.Close()
		t.file = nil
		t.writer = nil
		return err
	}
	return nil
}

func (t *Trace) Add(dir string, frame []byte, cmd string, seq *byte, note string) {
	if t == nil || len(frame) == 0 {
		return
	}
	rec := TraceRecord{
		Time:   time.Now(),
		Dir:    dir,
		Report: frame[0],
		Cmd:    cmd,
		Seq:    seq,
		Len:    len(frame),
		Hex:    fmt.Sprintf("%X", frame),
		Note:   note,
	}
	t.mu.Lock()
	t.ring[t.next] = rec
	t.next = (t.next + 1) % traceRingSize
	if t.count < traceRingSize {
		t.count++
	}
	if t.writer != nil {
		if line, err := json.Marshal(rec); err == nil {
			_, _ = t.writer.Write(append(line, '\n'))
		}
	}
	t.mu.Unlock()
}

func (t *Trace) Snapshot(limit int) []TraceRecord {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n := t.count
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]TraceRecord, 0, n)
	start := (t.next - n + traceRingSize) % traceRingSize
	for i := 0; i < n; i++ {
		out = append(out, t.ring[(start+i)%traceRingSize])
	}
	return out
}

func (t *Trace) Len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.count
}
