package pedal

import (
	"encoding/binary"
	"fmt"
	"strings"
)

const (
	ReportIDState       = 0x02
	ReportIDConfigRead  = 0x03
	ReportIDConfigWrite = 0x04
	ReportIDCommand     = 0x06
)

// CommandFrame builds a 64-byte report-ID 6 frame: "cmd" + payload.
func CommandFrame(cmd string, payload []byte) [ReportSize]byte {
	var f [ReportSize]byte
	f[0] = ReportIDCommand
	n := copy(f[1:], cmd)
	copy(f[1+n:], payload)
	return f
}

// SequencedFrame builds a command frame with a version byte and sequence
// immediately after the command name, as used by read_output/set_outputs.
func SequencedFrame(cmd string, version, seq byte, payload []byte) [ReportSize]byte {
	var f [ReportSize]byte
	f[0] = ReportIDCommand
	n := copy(f[1:], cmd)
	f[1+n] = version
	f[2+n] = seq
	copy(f[3+n:], payload)
	return f
}

// ConfigReadFrame requests one 62-byte config chunk.
func ConfigReadFrame(seq byte) [ReportSize]byte {
	var f [ReportSize]byte
	f[0] = ReportIDConfigRead
	f[1] = seq
	return f
}

// ConfigWriteFrame builds a legacy config write chunk.
func ConfigWriteFrame(seq byte, chunk []byte) [ReportSize]byte {
	var f [ReportSize]byte
	f[0] = ReportIDConfigWrite
	f[1] = seq
	copy(f[2:], chunk)
	return f
}

// CFG1Frame builds the modern config transfer frame.
func CFG1Frame(op byte, crc uint32, end uint16, payload []byte) [ReportSize]byte {
	var f [ReportSize]byte
	f[0] = ReportIDCommand
	copy(f[1:5], "CFG1")
	f[5] = op
	binary.LittleEndian.PutUint32(f[8:12], crc)
	binary.LittleEndian.PutUint16(f[12:14], end)
	copy(f[14:], payload)
	return f
}

// ParseOutput parses a report-ID 6 "OUT" reply.
func ParseOutput(r []byte) (Output, error) {
	var o Output
	if len(r) < OutputRecordBase+PedalCount*OutputRecordStride {
		return o, fmt.Errorf("%w: OUT reply too short (%d)", ErrStatus, len(r))
	}
	if r[0] != ReportIDCommand || string(r[1:4]) != "OUT" {
		return o, fmt.Errorf("%w: not an OUT reply", ErrStatus)
	}
	copy(o.Raw[:], r)
	o.Version = r[4]
	o.Seq = r[5]
	o.Status = r[6]
	if o.Status != 0 {
		return o, fmt.Errorf("%w: status %d", ErrStatus, o.Status)
	}
	for i := 0; i < PedalCount; i++ {
		off := OutputRecordBase + i*OutputRecordStride
		o.Pedals[i].A = int16(binary.LittleEndian.Uint16(r[off : off+2]))
		o.Pedals[i].Flag = r[off+2]
		o.Pedals[i].B = int16(binary.LittleEndian.Uint16(r[off+3 : off+5]))
	}
	if len(r) > 28 {
		o.ExtFlags = r[28] & 0x07
	}
	if len(r) >= 31 {
		o.ExtWord = binary.LittleEndian.Uint16(r[29:31]) & 0x0707
	}
	return o, nil
}

// PrintfBytes renders a frame as "06 72 65 ..." for logs.
func PrintfBytes(b []byte) string {
	var sb strings.Builder
	for i, v := range b {
		if i > 0 {
			sb.WriteByte(' ')
		}
		fmt.Fprintf(&sb, "%02X", v)
	}
	return sb.String()
}

// PrintableASCII extracts printable ASCII from a reply, starting at byte 1.
func PrintableASCII(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, v := range b[1:] {
		if v == 0 {
			break
		}
		if v >= 0x20 && v < 0x7f {
			sb.WriteByte(v)
		}
	}
	return strings.TrimSpace(sb.String())
}

// ParsePFReply returns a short description of any *_pf reply. The exact reply
// format is not confirmed, so callers treat a reply as an optional ACK only.
func ParsePFReply(r []byte) string {
	if len(r) == 0 {
		return ""
	}
	if r[0] == ReportIDCommand {
		return PrintableASCII(r)
	}
	return fmt.Sprintf("report %d (%d bytes)", r[0], len(r))
}
