package pedal

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type diagnosticInfo struct {
	GeneratedAt  time.Time       `json:"generatedAt"`
	AppVersion   string          `json:"appVersion"`
	GoVersion    string          `json:"goVersion"`
	OS           string          `json:"os"`
	Arch         string          `json:"arch"`
	State        SessionState    `json:"state"`
	Interfaces   []InterfaceInfo `json:"interfaces,omitempty"`
	InterfaceErr string          `json:"interfaceError,omitempty"`
	Descriptor   string          `json:"reportDescriptorHex,omitempty"`
	Notes        []string        `json:"notes"`
}

func marshalJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DiagnosticBundle builds a ZIP containing everything useful for support.
func (s *Session) DiagnosticBundle(appVersion string) (name string, data []byte, err error) {
	state := s.State()
	ifaces, ifErr := ListInterfaces()
	info := diagnosticInfo{
		GeneratedAt: time.Now(),
		AppVersion:  appVersion,
		GoVersion:   runtime.Version(),
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		State:       state,
		Interfaces:  ifaces,
		Notes: []string{
			"config.json is the decoded working configuration.",
			"config.bin is the exact 1084-byte blob that would be written.",
			"config.base.bin is the last verified on-device blob.",
			"trace.jsonl contains every USB report sent and received by this session.",
			"Report the app version, device PID, firmware version and any error text.",
		},
	}
	if ifErr != nil {
		info.InterfaceErr = ifErr.Error()
	}
	if s.dev != nil {
		if desc, derr := s.dev.ReportDescriptor(); derr == nil && len(desc) > 0 {
			info.Descriptor = fmt.Sprintf("%X", desc)
		}
	}
	infoJSON, _ := marshalJSON(info)
	cfg := s.ConfigRaw()
	base := s.BaseRaw()
	cfgJSON, _ := marshalJSON(state.Config)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, content []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	}
	if err := add("info.json", infoJSON); err != nil {
		return "", nil, err
	}
	if err := add("config.bin", cfg); err != nil {
		return "", nil, err
	}
	if !bytes.Equal(cfg, base) {
		if err := add("config.base.bin", base); err != nil {
			return "", nil, err
		}
	}
	if err := add("config.json", cfgJSON); err != nil {
		return "", nil, err
	}
	if err := add("config.hex", []byte(AnnotatedHex(cfg))); err != nil {
		return "", nil, err
	}
	var trace bytes.Buffer
	enc := json.NewEncoder(&trace)
	for _, rec := range s.TraceRecords(0) {
		_ = enc.Encode(rec)
	}
	if err := add("trace.jsonl", trace.Bytes()); err != nil {
		return "", nil, err
	}
	if info.Descriptor != "" {
		descBytes := make([]byte, 0, len(info.Descriptor)/2)
		for i := 0; i+1 < len(info.Descriptor); i += 2 {
			var b byte
			_, _ = fmt.Sscanf(info.Descriptor[i:i+2], "%02X", &b)
			descBytes = append(descBytes, b)
		}
		_ = add("report-descriptor.bin", descBytes)
		_ = add("report-descriptor.hex", []byte(info.Descriptor))
	}
	if err := add("README.txt", []byte(diagnosticReadme)); err != nil {
		return "", nil, err
	}
	if err := zw.Close(); err != nil {
		return "", nil, err
	}
	name = fmt.Sprintf("pedalbox-diag-%s.zip", time.Now().Format("20060102-150405"))
	return name, buf.Bytes(), nil
}

// WriteDiagnosticBundle writes the ZIP into dir and returns its path.
func (s *Session) WriteDiagnosticBundle(dir, appVersion string) (string, error) {
	name, data, err := s.DiagnosticBundle(appVersion)
	if err != nil {
		return "", err
	}
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

const diagnosticReadme = `SIMSONN Pedal Box diagnostic bundle
=====================================

Files:
  info.json            app/OS/device/interface information
  config.bin           exact 1084-byte working configuration
  config.base.bin      last verified on-device configuration (only if pending edits exist)
  config.json          decoded configuration (header + 8 axis records)
  config.hex           annotated hex dump
  trace.jsonl          every USB report sent/received (64-byte hex)
  report-descriptor.*  HID report descriptor, if the backend exposes it

Known unknowns in docs/SIMSONN_PLUS_X_PROTOCOL.md are marked [I] or [?].
Please include this ZIP and a short description of what you did when the
problem occurred. Do not power-cycle a device after an "uncertain" save
until the read-back result has been checked.
`

// AnnotatedHex renders a config blob with offsets, hex, ASCII, and axis labels.
func AnnotatedHex(b []byte) string {
	var sb strings.Builder
	for off := 0; off < len(b); off += 16 {
		end := off + 16
		if end > len(b) {
			end = len(b)
		}
		fmt.Fprintf(&sb, "%04X  ", off)
		for i := 0; i < 16; i++ {
			if off+i < end {
				fmt.Fprintf(&sb, "%02X ", b[off+i])
			} else {
				sb.WriteString("   ")
			}
			if i == 7 {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(" |")
		for i := off; i < end; i++ {
			c := b[i]
			if c < 0x20 || c > 0x7e {
				c = '.'
			}
			sb.WriteByte(c)
		}
		sb.WriteString("| ")
		sb.WriteString(FieldName(off))
		sb.WriteByte('\n')
	}
	return sb.String()
}
