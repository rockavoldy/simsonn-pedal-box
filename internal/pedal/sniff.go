package pedal

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	hid "github.com/sstallion/go-hid"
)

// SniffRecord is one unsolicited HID input report.
type SniffRecord struct {
	At     time.Time `json:"at"`
	Path   string    `json:"path"`
	Report uint8     `json:"report"`
	Len    int       `json:"len"`
	Hex    string    `json:"hex"`
}

// Sniff reads input reports without sending any commands. It is used when a
// firmware revision does not answer read_output: it shows whether live data is
// exposed on another HID interface (for example MI_00 as a joystick).
func Sniff(path string, duration time.Duration, jsonl bool, out io.Writer) error {
	if err := hid.Init(); err != nil {
		return err
	}
	if duration <= 0 {
		duration = 5 * time.Second
	}
	paths := []string{path}
	if path == "" {
		paths = nil
		if err := hid.Enumerate(VendorID, 0, func(d *hid.DeviceInfo) error {
			paths = append(paths, d.Path)
			return nil
		}); err != nil {
			return err
		}
	}
	if len(paths) == 0 {
		return fmt.Errorf("no HID interfaces found")
	}
	enc := json.NewEncoder(out)
	for _, p := range paths {
		dev, err := hid.OpenPath(p)
		if err != nil {
			fmt.Fprintf(out, "# cannot open %s: %v\n", p, err)
			continue
		}
		fmt.Fprintf(out, "# listening on %s for %s\n", p, duration)
		deadline := time.Now().Add(duration)
		buf := make([]byte, 64)
		for time.Now().Before(deadline) {
			n, err := dev.ReadWithTimeout(buf, 100*time.Millisecond)
			if err != nil {
				if errors.Is(err, hid.ErrTimeout) {
					continue
				}
				fmt.Fprintf(out, "# read error: %v\n", err)
				break
			}
			if n <= 0 {
				continue
			}
			data := append([]byte(nil), buf[:n]...)
			if jsonl {
				_ = enc.Encode(SniffRecord{At: time.Now(), Path: p, Report: data[0], Len: len(data), Hex: hex.EncodeToString(data)})
			} else {
				fmt.Fprintf(out, "%s %02X %s\n", time.Now().Format(time.RFC3339Nano), data[0], hex.EncodeToString(data))
			}
		}
		_ = dev.Close()
	}
	return nil
}
