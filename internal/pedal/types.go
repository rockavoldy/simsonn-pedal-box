package pedal

import (
	"errors"
	"fmt"
	"time"
)

const (
	VendorID = 0xddfd

	ProductPlusX       = 0x6011
	ProductPlusXV2     = 0x6017
	ProductProXUltraV2 = 0x6018
	ProductPlusXV15    = 0x6020
	ReportSize         = 64
	ConfigSize         = 0x43C
	ConfigAxisBase     = 0x40
	ConfigAxisStride   = 0x34
	ConfigAxisCount    = 8
	ConfigChunkSize    = 62
	ConfigChunkCount   = 18
	CFG1ChunkSize      = 50
	PedalCount         = 3
	OutputRecordBase   = 7
	OutputRecordStride = 5
	DefaultPollRateHz  = 100
	DefaultTimeout     = 750 * time.Millisecond
	PFReplyTimeout     = 180 * time.Millisecond
)

var (
	ErrNotConnected    = errors.New("pedal: not connected")
	ErrTimeout         = errors.New("pedal: device did not reply in time")
	ErrSequence        = errors.New("pedal: sequence mismatch")
	ErrStatus          = errors.New("pedal: device reported an error")
	ErrCFG1Unsupported = errors.New("pedal: firmware rejected the CFG1 transfer")
	ErrSaveUncertain   = errors.New("pedal: save result is uncertain; do not retry blindly")
	ErrNoMovement      = errors.New("pedal: not enough movement captured")
	ErrCalibrationClip = errors.New("pedal: calibration capture looks clipped; re-run it")
	ErrInvalidConfig   = errors.New("pedal: invalid configuration")
)

// Pedal identifies a physical pedal. The same index is the raw ADC axis slot;
// the output axis slot is Pedal+3.
type Pedal int

const (
	Throttle Pedal = iota
	Brake
	Clutch
)

func (p Pedal) String() string {
	switch p {
	case Throttle:
		return "throttle"
	case Brake:
		return "brake"
	case Clutch:
		return "clutch"
	default:
		return fmt.Sprintf("pedal(%d)", int(p))
	}
}

func (p Pedal) Valid() bool { return p >= Throttle && p <= Clutch }

func (p Pedal) PFCommand() string {
	switch p {
	case Throttle:
		return "t_pf"
	case Brake:
		return "b_pf"
	case Clutch:
		return "c_pf"
	default:
		return ""
	}
}

// RawAxis is the ADC/config input slot for the pedal.
func (p Pedal) RawAxis() int { return int(p) }

// OutputAxis is the paired output slot (0->3, 1->4, 2->5).
func (p Pedal) OutputAxis() int { return int(p) + 3 }

// ValueSource selects which 16-bit field of a live output record is used.
type ValueSource int

const (
	SourceAngle ValueSource = iota
	SourcePressure
	SourceAuto
)

func (s ValueSource) String() string {
	switch s {
	case SourcePressure:
		return "pressure"
	case SourceAuto:
		return "auto"
	default:
		return "angle"
	}
}

// Sample is one 5-byte live record.
type Sample struct {
	A    int16 `json:"a"`
	Flag uint8 `json:"flag"`
	B    int16 `json:"b"`
}

func (s Sample) Value(src ValueSource) int16 {
	if src == SourcePressure {
		return s.B
	}
	return s.A
}

// Output is a parsed read_output reply.
type Output struct {
	Version  uint8              `json:"version"`
	Seq      uint8              `json:"seq"`
	Status   uint8              `json:"status"`
	Pedals   [PedalCount]Sample `json:"pedals"`
	ExtFlags uint8              `json:"extFlags,omitempty"`
	ExtWord  uint16             `json:"extWord,omitempty"`
	Raw      [64]byte           `json:"-"`
	At       time.Time          `json:"at"`
}

// DeviceInfo describes the opened device.
type DeviceInfo struct {
	Name         string `json:"name"`
	VID          uint16 `json:"vid"`
	PID          uint16 `json:"pid"`
	Path         string `json:"path"`
	Serial       string `json:"serial,omitempty"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product,omitempty"`
	UsagePage    uint16 `json:"usagePage"`
	Usage        uint16 `json:"usage"`
	Interface    int    `json:"interface"`
	Bus          string `json:"bus,omitempty"`
	Release      uint16 `json:"release,omitempty"`
	Firmware     uint16 `json:"firmware,omitempty"`
	FirmwareSub  uint16 `json:"firmwareSub,omitempty"`
	DeviceName   string `json:"deviceName,omitempty"`
	Signature    string `json:"signature,omitempty"`
	LiveSource   string `json:"liveSource,omitempty"`
	Simulator    bool   `json:"simulator"`
}

// Device is the transport-independent pedal interface.
type Device interface {
	Info() DeviceInfo
	ReadSig() (string, error)
	ReadOutput() (Output, error)
	ReadRaw() ([]byte, error)
	ReadConfig() ([]byte, error)
	SendPF(p Pedal, payload [23]byte) ([]byte, error)
	SaveConfig(cfg []byte) (SaveResult, error)
	SaveConfigLegacy(cfg []byte) (SaveResult, error)
	ReportDescriptor() ([]byte, error)
	// SetCalibrationCapture forces raw vendor read_output samples (no
	// normalized joystick fallback) while a calibration capture is running.
	SetCalibrationCapture(on bool)
	Close() error
}

// SaveResult reports what happened during a persistent config write.
type SaveResult struct {
	Verified    bool      `json:"verified"`
	Uncertain   bool      `json:"uncertain"`
	Legacy      bool      `json:"legacy"`
	CRC         uint32    `json:"crc"`
	ReadBackCRC uint32    `json:"readBackCrc,omitempty"`
	Chunks      int       `json:"chunks"`
	Error       string    `json:"error,omitempty"`
	Warnings    []string  `json:"warnings,omitempty"`
	At          time.Time `json:"at"`
}

func (s SaveResult) OK() bool { return s.Verified && !s.Uncertain }
