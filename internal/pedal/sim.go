package pedal

import (
	"fmt"
	"hash/crc32"
	"math"
	"sync"
	"time"
)

const (
	FaultNone            = ""
	FaultSaveTimeout     = "save_timeout"
	FaultSaveCRC         = "save_crc"
	FaultReadTimeout     = "read_timeout"
	FaultPFNoReply       = "pf_no_reply"
	FaultSeqMismatch     = "seq_mismatch"
	FaultCFG1Unsupported = "cfg1_unsupported"
)

// SimDevice is an in-memory pedal used for development and tests.
type SimDevice struct {
	mu         sync.Mutex
	cfg        []byte
	seq        uint8
	trace      *Trace
	positions  [PedalCount]float64
	auto       bool
	started    time.Time
	fault      string
	info       DeviceInfo
	descriptor []byte
}

func OpenSim(trace *Trace) *SimDevice {
	if trace == nil {
		trace = NewTrace()
	}
	return &SimDevice{
		cfg:     DefaultConfig().Bytes(),
		trace:   trace,
		started: time.Now(),
		info: DeviceInfo{
			Name:         "SIMSONN Plus X (simulator)",
			VID:          VendorID,
			PID:          ProductPlusX,
			Path:         "sim://plus-x",
			Serial:       "SIM-0001",
			Manufacturer: "SIMSONN",
			Product:      "SIMSONN Plus X (simulator)",
			UsagePage:    0xFF00,
			Usage:        0x0001,
			Bus:          "virtual",
			Firmware:     2000,
			FirmwareSub:  2000,
			DeviceName:   "SIMSONN Plus X (simulator)",
			Signature:    "SG11 SIMULATOR",
			LiveSource:   "simulator",
			Simulator:    true,
		},
		descriptor: []byte{0x06, 0x00, 0xFF, 0x09, 0x01, 0xA1, 0x01, 0x85, 0x06, 0x75, 0x08, 0x95, 0x40, 0x09, 0x01, 0x81, 0x02, 0xC0},
	}
}

func (s *SimDevice) Info() DeviceInfo { return s.info }
func (s *SimDevice) ReportDescriptor() ([]byte, error) {
	return append([]byte(nil), s.descriptor...), nil
}
func (s *SimDevice) Close() error { return nil }

func (s *SimDevice) ReadSig() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info.Signature, nil
}

func (s *SimDevice) SetCalibrationCapture(bool) {}

func (s *SimDevice) ReadRaw() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := make([]byte, 12)
	r[0] = ReportIDCommand
	copy(r[1:], "RAW")
	for i := 0; i < PedalCount; i++ {
		r[4+i] = byte(int(s.positions[i] * 255))
	}
	s.trace.Add("rx", r, "read_raw", nil, "sim")
	return r, nil
}

func (s *SimDevice) ReadOutput() (Output, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault == FaultReadTimeout {
		return Output{}, ErrTimeout
	}
	if s.fault == FaultSeqMismatch {
		return Output{}, ErrSequence
	}
	s.seq++
	seq := s.seq
	now := time.Now()
	r := make([]byte, ReportSize)
	r[0] = ReportIDCommand
	copy(r[1:4], "OUT")
	r[4] = 3
	r[5] = seq
	r[6] = 0
	for i := 0; i < PedalCount; i++ {
		pos := s.positionLocked(i, now)
		// Simulated 16-bit hall angle and load-cell pressure, with a little noise.
		noise := int16(math.Sin(float64(now.UnixNano()/1e6)+float64(i)*17) * 2)
		a := int16(1200+pos*30000) + noise
		b := int16(1200+pos*29800) - noise
		off := OutputRecordBase + i*OutputRecordStride
		r[off] = byte(a)
		r[off+1] = byte(a >> 8)
		r[off+2] = 0
		r[off+3] = byte(b)
		r[off+4] = byte(b >> 8)
	}
	s.trace.Add("rx", r, "read_output", &seq, "sim")
	o, err := ParseOutput(r)
	if err != nil {
		return o, err
	}
	o.At = now
	return o, nil
}

func (s *SimDevice) positionLocked(i int, now time.Time) float64 {
	if !s.auto {
		return clampFloat(s.positions[i], 0, 1)
	}
	t := now.Sub(s.started).Seconds()
	switch i {
	case 0:
		return 0.5 + 0.5*math.Sin(t*1.2)
	case 1:
		return 0.5 + 0.5*math.Sin(t*0.8+1.4)
	default:
		return 0.5 + 0.5*math.Sin(t*1.0+2.8)
	}
}

func (s *SimDevice) SetPedal(p Pedal, value float64) error {
	if !p.Valid() {
		return fmt.Errorf("sim: invalid pedal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.positions[p] = clampFloat(value, 0, 1)
	return nil
}

func (s *SimDevice) SetAuto(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auto = on
	s.started = time.Now()
}

func (s *SimDevice) SetFault(f string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = f
}

func (s *SimDevice) Fault() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fault
}

func (s *SimDevice) ReadConfig() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault == FaultReadTimeout {
		return nil, ErrTimeout
	}
	return append([]byte(nil), s.cfg...), nil
}

func (s *SimDevice) SendPF(p Pedal, payload [23]byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cmd := p.PFCommand()
	frame := CommandFrame(cmd, payload[:])
	s.trace.Add("tx", frame[:], cmd, nil, "sim")
	if s.fault == FaultPFNoReply {
		return nil, nil
	}
	ack := make([]byte, 5)
	ack[0] = ReportIDCommand
	copy(ack[1:], "ACK")
	s.trace.Add("rx", ack, "ack", nil, "sim")
	return ack, nil
}

func (s *SimDevice) SaveConfig(cfg []byte) (SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault == FaultCFG1Unsupported {
		return SaveResult{CRC: crc32.ChecksumIEEE(cfg), At: time.Now()}, ErrCFG1Unsupported
	}
	return s.saveLocked(cfg, false)
}

func (s *SimDevice) SaveConfigLegacy(cfg []byte) (SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(cfg, true)
}

func (s *SimDevice) saveLocked(cfg []byte, legacy bool) (SaveResult, error) {
	if len(cfg) != ConfigSize {
		return SaveResult{}, fmt.Errorf("%w: size %d", ErrInvalidConfig, len(cfg))
	}
	res := SaveResult{CRC: crc32.ChecksumIEEE(cfg), At: time.Now(), Legacy: legacy}
	switch s.fault {
	case FaultSaveTimeout:
		res.Uncertain = true
		res.Error = ErrSaveUncertain.Error()
		return res, ErrSaveUncertain
	case FaultSaveCRC:
		bad := append([]byte(nil), cfg...)
		bad[ConfigAxisBase+axisCurve] ^= 0x01
		s.cfg = bad
		res.ReadBackCRC = crc32.ChecksumIEEE(bad)
		return res, fmt.Errorf("sim: verification failed")
	}
	s.cfg = append([]byte(nil), cfg...)
	res.Verified = true
	res.Chunks = (ConfigSize + CFG1ChunkSize - 1) / CFG1ChunkSize
	res.ReadBackCRC = res.CRC
	return res, nil
}
