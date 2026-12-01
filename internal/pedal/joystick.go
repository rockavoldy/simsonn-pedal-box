package pedal

import (
	"encoding/binary"
	"sync"
	"time"

	hid "github.com/sstallion/go-hid"
)

// joystickDrainMax bounds how many queued reports one read discards. It is
// larger than any OS input queue, so a full queue is always emptied.
const joystickDrainMax = 128

// joystickReader reads the standard generic-desktop joystick interface (MI_00).
// The Plus X exposes the live pedal axes there even when the vendor
// read_output command is silent or static.
type joystickReader struct {
	dev          hidTransport
	mu           sync.Mutex
	seq          uint8
	timeout      time.Duration
	trace        *Trace
	lastTrace    time.Time
	lastTraceOut Output
}

func openJoystick(opts OpenOptions) *joystickReader {
	var selected *hid.DeviceInfo
	_ = hid.Enumerate(VendorID, 0, func(d *hid.DeviceInfo) error {
		if opts.Serial != "" && d.SerialNbr != opts.Serial {
			return nil
		}
		if !opts.AllowAnyPID && len(opts.PIDs) > 0 && !containsPID(opts.PIDs, d.ProductID) {
			return nil
		}
		if d.UsagePage != 1 || d.Usage != 4 { // Generic Desktop / Joystick
			return nil
		}
		cp := *d
		selected = &cp
		return nil
	})
	if selected == nil {
		return nil
	}
	dev, err := hid.OpenPath(selected.Path)
	if err != nil {
		return nil
	}
	if err := dev.SetNonblock(false); err != nil {
		_ = dev.Close()
		return nil
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &joystickReader{dev: dev, timeout: timeout, trace: opts.Trace}
}

func (j *joystickReader) Close() error {
	if j == nil || j.dev == nil {
		return nil
	}
	return j.dev.Close()
}

func (j *joystickReader) read() (Output, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	deadline := time.Now().Add(j.timeout)
	buf := make([]byte, 64)
	for time.Now().Before(deadline) {
		n, err := j.dev.ReadWithTimeout(buf, 100*time.Millisecond)
		if err != nil {
			if err == hid.ErrTimeout {
				continue
			}
			return Output{}, err
		}
		if n <= 0 {
			continue
		}
		data := append([]byte(nil), buf[:n]...)
		if o, ok := parseJoystickReport(data); ok {
			// The OS queues input reports (hidapi asks Windows for 64, macOS
			// keeps 30) and MI_00 streams one every ~2 ms, so the report just
			// read is up to ~130 ms old. Drain what is already queued and keep
			// the newest one; otherwise calibration samples taken right after
			// the full-range reset still carry the previous calibration.
			for i := 0; i < joystickDrainMax; i++ {
				m, derr := j.dev.ReadWithTimeout(buf, 0)
				if derr != nil || m <= 0 {
					break
				}
				if newer, ok := parseJoystickReport(buf[:m]); ok {
					o = newer
					data = append(data[:0], buf[:m]...)
				}
			}
			j.seq++
			o.Seq = j.seq
			o.At = time.Now()
			if j.trace != nil {
				// The joystick streams at ~500 Hz. Logging every report would
				// evict the config/CFG1 frames from the diagnostic ring, so log
				// only when the axes change and at most 5 Hz.
				now := time.Now()
				if j.lastTrace.IsZero() || (now.Sub(j.lastTrace) >= 200*time.Millisecond && !sameLiveValues(j.lastTraceOut, o)) {
					j.trace.Add("rx", data, "joystick", &o.Seq, "")
					j.lastTrace = now
					j.lastTraceOut = o
				}
			}
			return o, nil
		}
	}
	return Output{}, ErrTimeout
}

// parseJoystickReport parses the observed MI_00 report:
//
//	report ID 1, 7 bytes:
//	  [1:3] int16 X (throttle)
//	  [3:5] int16 Y (brake)
//	  [5:7] int16 Z (clutch / unused)
//
// This is intentionally tolerant: any >=7-byte input report is interpreted
// with the same layout.
func parseJoystickReport(data []byte) (Output, bool) {
	if len(data) < 7 || data[0] != 1 {
		return Output{}, false
	}
	x := int16(binary.LittleEndian.Uint16(data[1:3]))
	y := int16(binary.LittleEndian.Uint16(data[3:5]))
	z := int16(binary.LittleEndian.Uint16(data[5:7]))
	var o Output
	o.Version = 1
	o.Pedals[0] = Sample{A: x, B: x}
	o.Pedals[1] = Sample{A: y, B: y}
	o.Pedals[2] = Sample{A: z, B: z}
	return o, true
}
