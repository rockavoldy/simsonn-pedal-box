package pedal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"sync"
	"time"

	hid "github.com/sstallion/go-hid"
)

type hidTransport interface {
	Write([]byte) (int, error)
	ReadWithTimeout([]byte, time.Duration) (int, error)
	Close() error
	GetReportDescriptor([]byte) (int, error)
}

type hidLink struct {
	dev        hidTransport
	mu         sync.Mutex
	seq        uint8
	outVersion byte
	timeout    time.Duration
	trace      *Trace
	reportSize int
}

type liveKind uint8

const (
	liveUnknown liveKind = iota
	liveVendor
	liveRaw
	liveJoystick
)

type HIDDevice struct {
	link         *hidLink
	joystick     *joystickReader
	info         DeviceInfo
	descriptor   []byte
	liveMu       sync.Mutex
	lastVendor   Output
	vendorStatic int
	live         liveKind
	calibCapture bool
	// vendorRetryAt suppresses the slow read_output probe after it failed.
	vendorRetryAt time.Time
}

const vendorRetryBackoff = 30 * time.Second

func listHIDInterfaces() ([]InterfaceInfo, error) {
	if err := hid.Init(); err != nil {
		return nil, err
	}
	var out []InterfaceInfo
	err := hid.Enumerate(VendorID, 0, func(d *hid.DeviceInfo) error {
		di := DeviceInfo{
			Name:         d.ProductStr,
			VID:          d.VendorID,
			PID:          d.ProductID,
			Path:         d.Path,
			Serial:       d.SerialNbr,
			Manufacturer: d.MfrStr,
			Product:      d.ProductStr,
			UsagePage:    d.UsagePage,
			Usage:        d.Usage,
			Interface:    d.InterfaceNbr,
			Bus:          d.BusType.String(),
			Release:      d.ReleaseNbr,
		}
		out = append(out, InterfaceInfo{
			DeviceInfo:  di,
			VendorUsage: d.UsagePage == 0 || d.UsagePage >= 0xFF00,
		})
		return nil
	})
	return out, err
}

func openHID(opts OpenOptions) (*HIDDevice, error) {
	if err := hid.Init(); err != nil {
		return nil, err
	}
	var candidates []*hid.DeviceInfo
	err := hid.Enumerate(VendorID, 0, func(d *hid.DeviceInfo) error {
		if opts.Path != "" && d.Path != opts.Path {
			return nil
		}
		if opts.Path == "" {
			if opts.Serial != "" && d.SerialNbr != opts.Serial {
				return nil
			}
			if !opts.AllowAnyPID && !containsPID(opts.PIDs, d.ProductID) {
				return nil
			}
			if d.UsagePage != 0 && d.UsagePage < 0xFF00 {
				return nil
			}
		}
		cp := *d
		candidates = append(candidates, &cp)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 && opts.Path == "" {
		// Some firmware exposes the vendor collection under an unusual usage
		// page. Fall back to all matching PIDs, but still probe read-only.
		_ = hid.Enumerate(VendorID, 0, func(d *hid.DeviceInfo) error {
			if opts.Serial != "" && d.SerialNbr != opts.Serial {
				return nil
			}
			if !opts.AllowAnyPID && !containsPID(opts.PIDs, d.ProductID) {
				return nil
			}
			cp := *d
			candidates = append(candidates, &cp)
			return nil
		})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("pedal: no SIMSONN Plus X HID interface found (VID 0x%04X)", VendorID)
	}

	var lastErr error
	for _, cand := range candidates {
		dev, err := hid.OpenPath(cand.Path)
		if err != nil {
			lastErr = err
			continue
		}
		link := &hidLink{
			dev:        dev,
			timeout:    opts.Timeout,
			trace:      opts.Trace,
			reportSize: opts.ReportSize,
		}
		if err := dev.SetNonblock(false); err != nil {
			_ = dev.Close()
			lastErr = err
			continue
		}
		// Probe with read-only commands. Some firmware revisions do not answer
		// read_sig, so read_output is the second attempt.
		sig, sigErr := link.readSig()
		if sigErr != nil {
			if _, outErr := link.readOutput(); outErr != nil {
				_ = dev.Close()
				lastErr = fmt.Errorf("interface %s: read_sig: %v; read_output: %v", cand.Path, sigErr, outErr)
				continue
			}
		}
		info := DeviceInfo{
			Name:         cand.ProductStr,
			VID:          cand.VendorID,
			PID:          cand.ProductID,
			Path:         cand.Path,
			Serial:       cand.SerialNbr,
			Manufacturer: cand.MfrStr,
			Product:      cand.ProductStr,
			UsagePage:    cand.UsagePage,
			Usage:        cand.Usage,
			Interface:    cand.InterfaceNbr,
			Bus:          cand.BusType.String(),
			Release:      cand.ReleaseNbr,
			Signature:    sig,
		}
		hd := &HIDDevice{link: link, info: info}
		if d, err := dev.GetDeviceInfo(); err == nil {
			hd.info.VendorUsagePage(d.UsagePage)
		}
		hd.descriptor = readDescriptor(dev)
		hd.joystick = openJoystick(opts)
		hd.info.LiveSource = "vendor"
		return hd, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("pedal: could not open a candidate interface")
	}
	return nil, lastErr
}

func containsPID(pids []uint16, pid uint16) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}

func (d *DeviceInfo) VendorUsagePage(page uint16) {
	if page != 0 {
		d.UsagePage = page
	}
}

func readDescriptor(dev *hid.Device) []byte {
	buf := make([]byte, 4096)
	n, err := dev.GetReportDescriptor(buf)
	if err != nil || n <= 0 {
		return nil
	}
	return append([]byte(nil), buf[:n]...)
}

func (h *HIDDevice) Info() DeviceInfo {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	return h.info
}

func (h *HIDDevice) Close() error {
	var err error
	if h.link != nil && h.link.dev != nil {
		err = h.link.dev.Close()
	}
	if h.joystick != nil {
		if jerr := h.joystick.Close(); err == nil {
			err = jerr
		}
	}
	return err
}
func (h *HIDDevice) ReportDescriptor() ([]byte, error) {
	return append([]byte(nil), h.descriptor...), nil
}

func (l *hidLink) nextSeq() byte {
	l.seq++
	return l.seq
}

func (l *hidLink) writeFrame(frame []byte, cmd string, seq *byte) error {
	if len(frame) == 0 {
		return nil
	}
	// Config reads are 2-byte output reports; everything else is a full report.
	if len(frame) == 2 {
		if err := l.writeRaw(frame); err != nil {
			padded := make([]byte, l.reportSize)
			copy(padded, frame)
			if err2 := l.writeRaw(padded); err2 != nil {
				return err
			}
		}
	} else {
		buf := make([]byte, l.reportSize)
		copy(buf, frame)
		if err := l.writeRaw(buf); err != nil {
			// Some hidapi builds expect report ID + report payload (65 bytes).
			padded := make([]byte, l.reportSize+1)
			copy(padded, frame)
			if err2 := l.writeRaw(padded); err2 != nil {
				return err
			}
		}
	}
	l.trace.Add("tx", frame, cmd, seq, "")
	return nil
}

func (l *hidLink) writeRaw(frame []byte) error {
	_, err := l.dev.Write(frame)
	return err
}

func (l *hidLink) readUntil(deadline time.Time, match func([]byte) bool) ([]byte, error) {
	buf := make([]byte, 64)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, ErrTimeout
		}
		if remaining > 100*time.Millisecond {
			remaining = 100 * time.Millisecond
		}
		n, err := l.dev.ReadWithTimeout(buf, remaining)
		if err != nil {
			if errors.Is(err, hid.ErrTimeout) {
				continue
			}
			return nil, err
		}
		if n <= 0 {
			continue
		}
		data := append([]byte(nil), buf[:n]...)
		l.trace.Add("rx", data, commandName(data), nil, "")
		if match(data) {
			return data, nil
		}
	}
}

func (l *hidLink) readSig() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := l.nextSeq()
	frame := CommandFrame("read_sig", nil)
	if err := l.writeFrame(frame[:], "read_sig", &seq); err != nil {
		return "", err
	}
	r, err := l.readUntil(time.Now().Add(l.timeout), func(r []byte) bool {
		return len(r) >= 4 && r[0] == ReportIDCommand && r[1] == 'S' && r[2] == 'G'
	})
	if err != nil {
		return "", err
	}
	return PrintableASCII(r), nil
}

func (l *hidLink) readOutput() (Output, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// Firmware 2.1.10 (signature SG1010) ignores version 3 and needs the
	// documented V2 fallback: "vout protocol downgrade to V2, retry
	// read_output" is present in the stock SSCore.dll. Try the cached
	// version first, then negotiate 3 -> 2 -> 1 -> 0.
	if l.outVersion != 0 {
		if o, err := l.readOutputVersionLocked(l.outVersion, l.timeout); err == nil {
			return o, nil
		}
		l.outVersion = 0
	}
	probeTimeout := l.timeout
	if probeTimeout > 300*time.Millisecond {
		probeTimeout = 300 * time.Millisecond
	}
	var lastErr error
	for _, v := range []byte{3, 2, 1, 0} {
		o, err := l.readOutputVersionLocked(v, probeTimeout)
		if err == nil {
			l.outVersion = v
			return o, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return Output{}, fmt.Errorf("read_output v3/v2/v1/v0: %w", lastErr)
	}
	return Output{}, ErrTimeout
}

func (l *hidLink) readOutputVersionLocked(version byte, timeout time.Duration) (Output, error) {
	seq := l.nextSeq()
	cmd := fmt.Sprintf("read_output(v%d)", version)
	frame := SequencedFrame("read_output", version, seq, nil)
	if err := l.writeFrame(frame[:], cmd, &seq); err != nil {
		return Output{}, err
	}
	r, err := l.readUntil(time.Now().Add(timeout), func(r []byte) bool {
		return len(r) >= 8 && r[0] == ReportIDCommand && string(r[1:4]) == "OUT" && r[5] == seq
	})
	if err != nil {
		return Output{}, err
	}
	o, err := ParseOutput(r)
	if err != nil {
		return o, err
	}
	o.At = time.Now()
	return o, nil
}

func (l *hidLink) readRaw() ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := l.nextSeq()
	frame := CommandFrame("read_raw", nil)
	if err := l.writeFrame(frame[:], "read_raw", &seq); err != nil {
		return nil, err
	}
	return l.readUntil(time.Now().Add(l.timeout), func(r []byte) bool {
		return len(r) > 1 && r[0] == ReportIDCommand
	})
}

func (l *hidLink) sendPF(p Pedal, payload [23]byte) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := l.nextSeq()
	cmd := p.PFCommand()
	frame := CommandFrame(cmd, payload[:])
	if err := l.writeFrame(frame[:], cmd, &seq); err != nil {
		return nil, err
	}
	// The exact reply format is unknown. Treat a reply as an optional ACK and
	// never fail the apply just because the firmware stays silent.
	r, err := l.readUntil(time.Now().Add(PFReplyTimeout), func(r []byte) bool {
		return len(r) > 1 && r[0] == ReportIDCommand
	})
	if err != nil {
		if errors.Is(err, ErrTimeout) {
			return nil, nil
		}
		return nil, err
	}
	return r, nil
}

func (l *hidLink) readConfig() ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.readConfigLocked()
}

func (l *hidLink) readConfigLocked() ([]byte, error) {
	out := make([]byte, 0, ConfigChunkCount*ConfigChunkSize)
	pending := make(map[int][]byte)
	for seq := 1; seq <= ConfigChunkCount; seq++ {
		if chunk, ok := pending[seq]; ok {
			delete(pending, seq)
			out = appendChunk(out, chunk)
			continue
		}
		var chunk []byte
		var err error
		for attempt := 0; attempt < 2; attempt++ {
			frame := ConfigReadFrame(byte(seq))
			// The stock app sends only "03 <seq>" for a config read. If that
			// gets no reply, retry with a full 64-byte report because a few
			// hidapi backends/firmware revisions want the padded form.
			if attempt == 0 {
				if werr := l.writeFrame(frame[:2], "config_read", nil); werr != nil {
					err = werr
					continue
				}
			} else {
				if werr := l.writeRaw(frame[:]); werr != nil {
					err = werr
					continue
				}
				l.trace.Add("tx", frame[:], "config_read(full)", nil, "fallback")
			}
			chunk, err = l.readConfigChunk(time.Now().Add(l.timeout), seq, pending)
			if err == nil {
				break
			}
		}
		if err != nil {
			return nil, fmt.Errorf("config chunk %d: %w", seq, err)
		}
		out = appendChunk(out, chunk)
	}
	if len(out) < ConfigSize {
		return nil, fmt.Errorf("%w: short config (%d bytes)", ErrInvalidConfig, len(out))
	}
	return out[:ConfigSize], nil
}

func appendChunk(out []byte, chunk []byte) []byte {
	data := make([]byte, ConfigChunkSize)
	if len(chunk) > 2 {
		copy(data, chunk[2:])
	}
	return append(out, data...)
}

func (l *hidLink) readConfigChunk(deadline time.Time, want int, pending map[int][]byte) ([]byte, error) {
	for {
		r, err := l.readUntil(deadline, func(r []byte) bool {
			return len(r) >= 2 && r[0] == ReportIDConfigRead
		})
		if err != nil {
			return nil, err
		}
		got := int(r[1])
		if got == want {
			return r, nil
		}
		if got >= 1 && got <= ConfigChunkCount {
			pending[got] = r
		}
	}
}

func (l *hidLink) saveConfigCFG1(cfg []byte) (SaveResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(cfg) != ConfigSize {
		return SaveResult{}, fmt.Errorf("%w: size %d", ErrInvalidConfig, len(cfg))
	}
	crc := crc32.ChecksumIEEE(cfg)
	res := SaveResult{CRC: crc, At: time.Now()}

	if _, err := l.cfg1Step(1, crc, ConfigSize, nil, 2); err != nil {
		return res, fmt.Errorf("%w: start failed (firmware may not support CFG1): %v", ErrCFG1Unsupported, err)
	}
	for off := 0; off < ConfigSize; off += CFG1ChunkSize {
		end := off + CFG1ChunkSize
		if end > ConfigSize {
			end = ConfigSize
		}
		if _, err := l.cfg1Step(2, crc, uint16(end), cfg[off:end], 2); err != nil {
			return res, fmt.Errorf("CFG1 op2 at %d: %w", off, err)
		}
		res.Chunks++
	}
	if _, err := l.cfg1Step(3, crc, 0, nil, 2); err != nil {
		return res, fmt.Errorf("CFG1 op3: %w", err)
	}
	if _, err := l.cfg1Step(4, crc, 0, nil, 1); err != nil {
		res.Uncertain = true
		res.Error = err.Error()
		return res, fmt.Errorf("%w: op4: %v", ErrSaveUncertain, err)
	}

	readBack, err := l.readConfigLocked()
	if err != nil {
		res.Uncertain = true
		res.Error = err.Error()
		return res, fmt.Errorf("%w: read-back: %v", ErrSaveUncertain, err)
	}
	res.ReadBackCRC = crc32.ChecksumIEEE(readBack)
	res.Verified = bytes.Equal(readBack, cfg)
	if !res.Verified {
		return res, fmt.Errorf("save verification failed: read-back CRC 0x%08X != 0x%08X", res.ReadBackCRC, crc)
	}
	return res, nil
}

func (l *hidLink) cfg1Step(op byte, crc uint32, end uint16, payload []byte, attempts int) ([]byte, error) {
	var lastErr error
	for i := 0; i < attempts; i++ {
		frame := CFG1Frame(op, crc, end, payload)
		if err := l.writeFrame(frame[:], fmt.Sprintf("CFG1 op%d", op), nil); err != nil {
			lastErr = err
			continue
		}
		r, err := l.readUntil(time.Now().Add(l.timeout), func(r []byte) bool {
			return len(r) >= 6 && r[0] == ReportIDCommand && string(r[1:5]) == "CFG1" && r[5] == op
		})
		if err == nil {
			return r, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (l *hidLink) saveConfigLegacy(cfg []byte) (SaveResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(cfg) != ConfigSize {
		return SaveResult{}, fmt.Errorf("%w: size %d", ErrInvalidConfig, len(cfg))
	}
	res := SaveResult{CRC: crc32.ChecksumIEEE(cfg), Legacy: true, At: time.Now()}

	// The stock writer starts with an empty report-4 frame (sequence 0),
	// then sends 18 chunks of 62 bytes with sequence 1..18. The device
	// acknowledges sequence+1 (with a same-sequence fallback for tolerance).
	startFrame := ConfigWriteFrame(0, nil)
	if err := l.writeLegacyChunk(startFrame, 0, 2); err != nil {
		return res, fmt.Errorf("legacy start: %w", err)
	}
	for seq := 1; seq <= ConfigChunkCount; seq++ {
		off := (seq - 1) * ConfigChunkSize
		chunk := make([]byte, ConfigChunkSize)
		if off < len(cfg) {
			copy(chunk, cfg[off:])
		}
		frame := ConfigWriteFrame(byte(seq), chunk)
		if seq == ConfigChunkCount {
			// The stock writer does not wait for an ACK on the final chunk.
			// Send it and give the device a short moment to commit.
			if err := l.writeFrame(frame[:], "config_write", nil); err != nil {
				res.Uncertain = true
				res.Error = err.Error()
				return res, fmt.Errorf("legacy final chunk: %w", err)
			}
			_, _ = l.readUntil(time.Now().Add(50*time.Millisecond), func(r []byte) bool {
				return len(r) >= 2 && r[0] == ReportIDConfigWrite
			})
			time.Sleep(30 * time.Millisecond)
			res.Chunks++
			break
		}
		if err := l.writeLegacyChunk(frame, seq, 2); err != nil {
			res.Uncertain = res.Chunks > 0
			res.Error = err.Error()
			return res, fmt.Errorf("legacy chunk %d of %d failed (config may be partially written): %w", seq, ConfigChunkCount, err)
		}
		res.Chunks++
	}
	readBack, err := l.readConfigLocked()
	if err != nil {
		time.Sleep(120 * time.Millisecond)
		readBack, err = l.readConfigLocked()
	}
	if err != nil {
		res.Uncertain = true
		res.Error = err.Error()
		return res, fmt.Errorf("%w: read-back: %v", ErrSaveUncertain, err)
	}
	res.ReadBackCRC = crc32.ChecksumIEEE(readBack)
	res.Verified = bytes.Equal(readBack, cfg)
	if !res.Verified {
		time.Sleep(120 * time.Millisecond)
		readBack, err = l.readConfigLocked()
		if err == nil {
			res.ReadBackCRC = crc32.ChecksumIEEE(readBack)
			res.Verified = bytes.Equal(readBack, cfg)
		}
	}
	if !res.Verified {
		res.Uncertain = true
		return res, fmt.Errorf("legacy save verification failed: CRC 0x%08X != 0x%08X", res.ReadBackCRC, res.CRC)
	}
	return res, nil
}

func (l *hidLink) writeLegacyChunk(frame [ReportSize]byte, seq int, attempts int) error {
	var lastErr error
	for i := 0; i < attempts; i++ {
		if err := l.writeFrame(frame[:], "config_write", nil); err != nil {
			lastErr = err
			continue
		}
		_, err := l.readUntil(time.Now().Add(l.timeout), func(r []byte) bool {
			if len(r) < 2 || r[0] != ReportIDConfigWrite {
				return false
			}
			// Stock expects seq+1; accept the echoed seq as a fallback.
			return int(r[1]) == seq+1 || int(r[1]) == seq
		})
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func (l *hidLink) raw(reportID byte, payload []byte, timeout time.Duration) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var frame []byte
	if reportID == ReportIDConfigRead && len(payload) <= 1 {
		frame = append([]byte{reportID}, payload...)
	} else {
		frame = make([]byte, l.reportSize)
		frame[0] = reportID
		copy(frame[1:], payload)
	}
	if err := l.writeRaw(frame); err != nil {
		return nil, err
	}
	l.trace.Add("tx", frame, "raw", nil, "")
	if timeout <= 0 {
		timeout = l.timeout
	}
	return l.readUntil(time.Now().Add(timeout), func(r []byte) bool {
		return len(r) > 0 && r[0] == reportID
	})
}

func (h *HIDDevice) ReadSig() (string, error) { return h.link.readSig() }

// SetCalibrationCapture marks the start/end of a calibration capture. While
// active, the static-vendor-to-joystick switch is disabled so the capture
// stays on one live source.
func (h *HIDDevice) SetCalibrationCapture(on bool) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()
	h.calibCapture = on
	if on {
		// A vendor read_output source may be static (the Plus X firmware
		// answers read_output without an OUT frame, and some revisions return
		// a frozen OUT record). The normal polling path switches away from it,
		// but that switch is disabled while a capture is pinned, so prefer a
		// live raw or joystick source now. Calibration must never run for
		// several seconds on a frozen value.
		if h.live == liveVendor || h.live == liveUnknown {
			if _, err := h.link.readRawValues(); err == nil {
				h.live = liveRaw
			} else if h.joystick != nil {
				if _, err := h.joystick.read(); err == nil {
					h.live = liveJoystick
				}
			}
		}
		switch h.live {
		case liveRaw:
			h.info.LiveSource = "raw"
		case liveJoystick:
			h.info.LiveSource = "joystick"
		default:
			h.info.LiveSource = "vendor"
		}
	}
}

func (h *HIDDevice) ReadOutput() (Output, error) {
	h.liveMu.Lock()
	defer h.liveMu.Unlock()

	// While a calibration capture runs, never change source. A single failed
	// read used to drop into the probe below and switch raw -> joystick, so
	// one capture mixed raw sensor counts with normalized joystick values and
	// produced a garbage min/max. Report the error and retry the same source
	// on the next tick instead.
	if h.calibCapture && h.live != liveUnknown {
		switch h.live {
		case liveJoystick:
			if h.joystick != nil {
				return h.joystick.read()
			}
		case liveRaw:
			return h.link.readRawValues()
		case liveVendor:
			return h.link.readOutput()
		}
	}

	// Reuse the source that worked last time.
	switch h.live {
	case liveJoystick:
		if h.joystick != nil {
			if o, err := h.joystick.read(); err == nil {
				h.info.LiveSource = "joystick"
				return o, nil
			}
		}
		h.live = liveUnknown
	case liveRaw:
		if o, err := h.link.readRawValues(); err == nil {
			h.info.LiveSource = "raw"
			return o, nil
		}
		h.live = liveUnknown
	case liveVendor:
		if o, err := h.readVendorLocked(); err == nil {
			return o, nil
		}
		h.live = liveUnknown
	}

	// Probe in order: vendor read_output, raw read_raw, then the normalized
	// MI_00 joystick. The Plus X answers read_output with only "OK" (no OUT),
	// but read_raw returns "OK" plus three int16 raw values.
	// The Plus X never answers read_output with OUT, and the v3/v2/v1/v0
	// probe costs ~1.2 s of timeouts. Skip it for a while after it fails so
	// every source re-probe does not stall live polling (and calibration).
	var lastErr error
	if time.Now().After(h.vendorRetryAt) {
		if o, err := h.readVendorLocked(); err == nil {
			h.live = liveVendor
			return o, nil
		} else {
			lastErr = err
			h.vendorRetryAt = time.Now().Add(vendorRetryBackoff)
		}
	}
	if o, err := h.link.readRawValues(); err == nil {
		h.live = liveRaw
		h.info.LiveSource = "raw"
		return o, nil
	} else {
		lastErr = err
	}
	if h.joystick != nil {
		if j, jerr := h.joystick.read(); jerr == nil {
			h.live = liveJoystick
			h.info.LiveSource = "joystick"
			return j, nil
		} else if lastErr == nil {
			lastErr = jerr
		}
	}
	if lastErr == nil {
		lastErr = ErrTimeout
	}
	return Output{}, lastErr
}

func (h *HIDDevice) readVendorLocked() (Output, error) {
	o, err := h.link.readOutput()
	if err != nil {
		return Output{}, err
	}
	if h.lastVendor.At.IsZero() || !sameLiveValues(h.lastVendor, o) {
		h.vendorStatic = 0
	} else {
		h.vendorStatic++
	}
	h.lastVendor = o
	if !h.calibCapture && h.joystick != nil && h.vendorStatic >= 3 {
		if j, jerr := h.joystick.read(); jerr == nil {
			h.live = liveJoystick
			h.info.LiveSource = "joystick"
			return j, nil
		}
	}
	h.info.LiveSource = "vendor"
	return o, nil
}

// readRawValues sends read_raw and parses the observed reply:
//
//	06 'O' 'K' <int16 throttle> <int16 brake> <int16 clutch>
//
// The stock calibration dialog reads this packet for its raw Vout data.
func (l *hidLink) readRawValues() (Output, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// "06 'O' 'K'" is also the *_pf ACK (confirmed in the 2026-11-15 trace)
	// and, per the protocol notes, the Plus X reply to read_output. Discard
	// anything already queued so a late reply to an earlier command is not
	// taken as this read_raw's values.
	l.drainLocked()
	frame := CommandFrame("read_raw", nil)
	if err := l.writeFrame(frame[:], "read_raw", nil); err != nil {
		return Output{}, err
	}
	r, err := l.readUntil(time.Now().Add(l.timeout), func(r []byte) bool {
		return len(r) >= 9 && r[0] == ReportIDCommand && r[1] == 'O' && r[2] == 'K'
	})
	if err != nil {
		return Output{}, err
	}
	var o Output
	o.At = time.Now()
	nonzero := false
	for i := 0; i < PedalCount; i++ {
		off := 3 + i*2
		v := int16(binary.LittleEndian.Uint16(r[off : off+2]))
		if v != 0 {
			nonzero = true
		}
		o.Pedals[i] = Sample{A: v, B: v}
	}
	if !nonzero {
		return Output{}, fmt.Errorf("read_raw: empty OK reply")
	}
	return o, nil
}

// drainLocked discards input reports that are already queued. It is bounded so
// a device that streams continuously cannot keep it spinning.
func (l *hidLink) drainLocked() {
	buf := make([]byte, 64)
	for i := 0; i < 64; i++ {
		n, err := l.dev.ReadWithTimeout(buf, 0)
		if err != nil || n <= 0 {
			return
		}
		l.trace.Add("rx", append([]byte(nil), buf[:n]...), commandName(buf[:n]), nil, "stale")
	}
}

func sameLiveValues(a, b Output) bool {
	if a.Version != b.Version || a.Status != b.Status {
		return false
	}
	for i := 0; i < PedalCount; i++ {
		if a.Pedals[i] != b.Pedals[i] {
			return false
		}
	}
	return true
}
func (h *HIDDevice) ReadRaw() ([]byte, error)    { return h.link.readRaw() }
func (h *HIDDevice) ReadConfig() ([]byte, error) { return h.link.readConfig() }
func (h *HIDDevice) SaveConfig(cfg []byte) (SaveResult, error) {
	return h.link.saveConfigCFG1(cfg)
}
func (h *HIDDevice) SaveConfigLegacy(cfg []byte) (SaveResult, error) {
	return h.link.saveConfigLegacy(cfg)
}
func (h *HIDDevice) SendPF(p Pedal, payload [23]byte) ([]byte, error) {
	return h.link.sendPF(p, payload)
}

func commandName(r []byte) string {
	if len(r) == 0 {
		return ""
	}
	switch r[0] {
	case ReportIDCommand:
		if len(r) >= 5 && string(r[1:5]) == "CFG1" {
			return fmt.Sprintf("CFG1 op%d", r[5])
		}
		if len(r) >= 4 && string(r[1:4]) == "OUT" {
			return "read_output"
		}
		if len(r) >= 3 && string(r[1:3]) == "SG" {
			return "read_sig"
		}
		n := 0
		for n < len(r)-1 && n < 20 {
			c := r[1+n]
			if c < 0x20 || c > 0x7e || c == ' ' {
				break
			}
			n++
		}
		if n > 0 {
			return string(r[1 : 1+n])
		}
	case ReportIDConfigRead:
		return "config_chunk"
	case ReportIDConfigWrite:
		return "config_ack"
	case ReportIDState:
		return "state"
	}
	return fmt.Sprintf("report%d", r[0])
}
