package pedal

import (
	"fmt"
	"time"
)

// OpenOptions controls device discovery.
type OpenOptions struct {
	Sim         bool
	Path        string
	Serial      string
	PIDs        []uint16
	AllowAnyPID bool
	Timeout     time.Duration
	Trace       *Trace
	ReportSize  int
}

var PlusXFamilyPIDs = []uint16{
	ProductPlusX,
	ProductPlusXV2,
	ProductProXUltraV2,
	ProductPlusXV15,
}

// Open opens the simulator or the first suitable HID interface.
func Open(opts OpenOptions) (Device, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.ReportSize == 0 {
		opts.ReportSize = ReportSize
	}
	if opts.Trace == nil {
		opts.Trace = NewTrace()
	}
	if opts.Sim {
		return OpenSim(opts.Trace), nil
	}
	if len(opts.PIDs) == 0 && !opts.AllowAnyPID {
		opts.PIDs = PlusXFamilyPIDs
	}
	return openHID(opts)
}

// InterfaceInfo describes an enumerated candidate without opening it.
type InterfaceInfo struct {
	DeviceInfo
	VendorUsage bool `json:"vendorUsage"`
}

// ListInterfaces enumerates SIMSONN HID interfaces for diagnostics.
func ListInterfaces() ([]InterfaceInfo, error) {
	return listHIDInterfaces()
}

func withReportSize(frame [ReportSize]byte, size int) []byte {
	if size <= 0 || size > ReportSize {
		size = ReportSize
	}
	return frame[:size]
}

func describeTimeout(err error, cmd string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", cmd, err)
}
