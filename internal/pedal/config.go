package pedal

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"math"
	"strings"
)

const (
	offFirmwareVersion = 0x000
	offFirmwareSub     = 0x002
	offDeviceName      = 0x004
	offUSBExchange     = 0x021
	offVID             = 0x3EE
	offPID             = 0x3F0

	axisCalibMin      = 0x00
	axisCalibCenter   = 0x02
	axisCalibMax      = 0x04
	axisOldCalibMin   = 0x06
	axisOldCalibMax   = 0x08
	axisFlags         = 0x0A
	axisCurve         = 0x0B
	axisResolution    = 0x16
	axisDeadbandDyn   = 0x17
	axisSourceMain    = 0x18
	axisSourceSecond  = 0x19
	axisDivider       = 0x1D
	axisI2C           = 0x1E
	axisButtonTypes   = 0x1F
	axisPrescaler     = 0x20
	axisLeftDeadband  = 0x22
	axisRightDeadband = 0x23
	axisColor1        = 0x24
	axisColor2        = 0x28
	axisLightModel    = 0x2C
	axisBrightness    = 0x2D
	axisLightSpeed    = 0x2E
	axisLightControl  = 0x2F
)

// Config is a validated 1084-byte device configuration blob.
type Config struct {
	b []byte
}

func NewConfig(raw []byte) (*Config, error) {
	if len(raw) != ConfigSize {
		return nil, fmt.Errorf("%w: expected %d bytes, got %d", ErrInvalidConfig, ConfigSize, len(raw))
	}
	c := &Config{b: append([]byte(nil), raw...)}
	return c, nil
}

func (c *Config) Bytes() []byte  { return append([]byte(nil), c.b...) }
func (c *Config) Clone() *Config { return &Config{b: append([]byte(nil), c.b...)} }
func (c *Config) CRC32() uint32  { return crc32.ChecksumIEEE(c.b) }

func (c *Config) U16(off int) uint16       { return binary.LittleEndian.Uint16(c.b[off : off+2]) }
func (c *Config) I16(off int) int16        { return int16(c.U16(off)) }
func (c *Config) U32(off int) uint32       { return binary.LittleEndian.Uint32(c.b[off : off+4]) }
func (c *Config) PutU16(off int, v uint16) { binary.LittleEndian.PutUint16(c.b[off:off+2], v) }
func (c *Config) PutI16(off int, v int16)  { c.PutU16(off, uint16(v)) }
func (c *Config) PutU32(off int, v uint32) { binary.LittleEndian.PutUint32(c.b[off:off+4], v) }

func AxisOffset(index int) int { return ConfigAxisBase + index*ConfigAxisStride }

func (c *Config) AxisCalibration(index int) (min, center, max int16) {
	a := AxisOffset(index)
	return c.I16(a + axisCalibMin), c.I16(a + axisCalibCenter), c.I16(a + axisCalibMax)
}

func (c *Config) AxisOldCalibration(index int) (min, max int16) {
	a := AxisOffset(index)
	return c.I16(a + axisOldCalibMin), c.I16(a + axisOldCalibMax)
}

func (c *Config) AxisCurve(index int) [CurvePoints]int8 {
	var out [CurvePoints]int8
	a := AxisOffset(index)
	for i := range out {
		out[i] = int8(c.b[a+axisCurve+i])
	}
	return out
}

func (c *Config) AxisDeadbands(index int) (left, right uint8) {
	a := AxisOffset(index)
	return c.b[a+axisLeftDeadband], c.b[a+axisRightDeadband]
}

func (c *Config) AxisFlags(index int) uint8 { return c.b[AxisOffset(index)+axisFlags] }
func (c *Config) AxisSourceMain(index int) int8 {
	return int8(c.b[AxisOffset(index)+axisSourceMain])
}

// axisFlagInverted is bit1 of an axis flags byte.
const axisFlagInverted = 0x02

// AxisInverted reports whether an axis has its Inverted flag set.
func (c *Config) AxisInverted(index int) bool {
	return c.b[AxisOffset(index)+axisFlags]&axisFlagInverted != 0
}

// SetAxisInverted sets or clears an axis's Inverted flag, preserving the other
// flag bits.
func (c *Config) SetAxisInverted(index int, inverted bool) {
	a := AxisOffset(index)
	if inverted {
		c.b[a+axisFlags] |= axisFlagInverted
	} else {
		c.b[a+axisFlags] &^= axisFlagInverted
	}
}

// AxisInfo is the JSON-friendly view of one 52-byte axis record.
type AxisInfo struct {
	Index         int                  `json:"index"`
	Role          string               `json:"role"`
	CalibMin      int16                `json:"calibMin"`
	CalibCenter   int16                `json:"calibCenter"`
	CalibMax      int16                `json:"calibMax"`
	OldCalibMin   int16                `json:"oldCalibMin"`
	OldCalibMax   int16                `json:"oldCalibMax"`
	Flags         uint8                `json:"flags"`
	OutEnabled    bool                 `json:"outEnabled"`
	Inverted      bool                 `json:"inverted"`
	Centered      bool                 `json:"centered"`
	Function      uint8                `json:"function"`
	Filter        uint8                `json:"filter"`
	Curve         [CurvePoints]int8    `json:"curve"`
	CurvePercent  [CurvePoints]float64 `json:"curvePercent"`
	Resolution    uint8                `json:"resolution"`
	Channel       uint8                `json:"channel"`
	DeadbandSize  uint8                `json:"deadbandSize"`
	DynDeadband   bool                 `json:"dynDeadband"`
	SourceMain    int8                 `json:"sourceMain"`
	SourceSecond  uint8                `json:"sourceSecond"`
	OffsetAngle   uint8                `json:"offsetAngle"`
	LeftDeadband  uint8                `json:"leftDeadband"`
	RightDeadband uint8                `json:"rightDeadband"`
	LightModel    uint8                `json:"lightModel"`
	Brightness    uint8                `json:"brightness"`
	LightSpeed    uint8                `json:"lightSpeed"`
	LightControl  uint8                `json:"lightControl"`
	RawHex        string               `json:"rawHex"`
}

func (c *Config) AxisInfo(index int) AxisInfo {
	if index < 0 || index >= ConfigAxisCount {
		return AxisInfo{}
	}
	a := AxisOffset(index)
	lo, ctr, hi := c.AxisCalibration(index)
	olo, ohi := c.AxisOldCalibration(index)
	flags := c.b[a+axisFlags]
	res := c.b[a+axisResolution]
	db := c.b[a+axisDeadbandDyn]
	src2 := c.b[a+axisSourceSecond]
	curve := c.AxisCurve(index)
	role := "unused"
	switch {
	case index < 3:
		role = "input"
	case index < 6:
		role = "output"
	}
	return AxisInfo{
		Index:         index,
		Role:          role,
		CalibMin:      lo,
		CalibCenter:   ctr,
		CalibMax:      hi,
		OldCalibMin:   olo,
		OldCalibMax:   ohi,
		Flags:         flags,
		OutEnabled:    flags&0x01 != 0,
		Inverted:      flags&0x02 != 0,
		Centered:      flags&0x04 != 0,
		Function:      (flags >> 3) & 0x03,
		Filter:        (flags >> 5) & 0x07,
		Curve:         curve,
		CurvePercent:  DecodeCurve(curve),
		Resolution:    res & 0x0F,
		Channel:       res >> 4,
		DeadbandSize:  db & 0x7F,
		DynDeadband:   db&0x80 != 0,
		SourceMain:    int8(c.b[a+axisSourceMain]),
		SourceSecond:  src2 & 0x07,
		OffsetAngle:   src2 >> 3,
		LeftDeadband:  c.b[a+axisLeftDeadband],
		RightDeadband: c.b[a+axisRightDeadband],
		LightModel:    c.b[a+axisLightModel],
		Brightness:    c.b[a+axisBrightness],
		LightSpeed:    c.b[a+axisLightSpeed],
		LightControl:  c.b[a+axisLightControl],
		RawHex:        hex.EncodeToString(c.b[a : a+ConfigAxisStride]),
	}
}

// ConfigSummary is what the UI needs without the full blob.
type ConfigSummary struct {
	Size            int        `json:"size"`
	CRC32           uint32     `json:"crc32"`
	FirmwareVersion uint16     `json:"firmwareVersion"`
	FirmwareSub     uint16     `json:"firmwareSub"`
	DeviceName      string     `json:"deviceName"`
	USBExchange     uint8      `json:"usbExchange"`
	VID             uint16     `json:"vid"`
	PID             uint16     `json:"pid"`
	Axes            []AxisInfo `json:"axes"`
}

func (c *Config) Summary() ConfigSummary {
	s := ConfigSummary{
		Size:            len(c.b),
		CRC32:           c.CRC32(),
		FirmwareVersion: c.U16(offFirmwareVersion),
		FirmwareSub:     c.U16(offFirmwareSub),
		USBExchange:     c.b[offUSBExchange],
		VID:             c.U16(offVID),
		PID:             c.U16(offPID),
	}
	name := c.b[offDeviceName : offDeviceName+29]
	if i := strings.IndexByte(string(name), 0); i >= 0 {
		name = name[:i]
	}
	s.DeviceName = strings.TrimSpace(string(name))
	for i := 0; i < ConfigAxisCount; i++ {
		s.Axes = append(s.Axes, c.AxisInfo(i))
	}
	return s
}

// Validate performs structural sanity checks before a write.
func (c *Config) Validate(expectedPIDs []uint16) error {
	if len(c.b) != ConfigSize {
		return fmt.Errorf("%w: size %d", ErrInvalidConfig, len(c.b))
	}
	vid := c.U16(offVID)
	if vid != VendorID {
		return fmt.Errorf("%w: unexpected VID 0x%04X", ErrInvalidConfig, vid)
	}
	pid := c.U16(offPID)
	if len(expectedPIDs) > 0 {
		ok := false
		for _, p := range expectedPIDs {
			if pid == p {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("%w: unexpected PID 0x%04X", ErrInvalidConfig, pid)
		}
	}
	if c.U16(offFirmwareVersion) == 0xFFFF {
		return fmt.Errorf("%w: firmware version looks uninitialised", ErrInvalidConfig)
	}
	return nil
}

func (c *Config) SetCalibration(p Pedal, min, center, max int16, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("calibration: invalid pedal %d", p)
	}
	if min > center || center > max {
		return fmt.Errorf("calibration: need min <= center <= max (got %d, %d, %d)", min, center, max)
	}
	apply := func(axis int) {
		a := AxisOffset(axis)
		// old_calib_* is the un-deadbanded electrical range. The stock app
		// derives the live response window from these values, so calibration
		// must refresh them; otherwise repeated calibrations compound.
		c.PutI16(a+axisOldCalibMin, min)
		c.PutI16(a+axisOldCalibMax, max)
		left, right := c.AxisDeadbands(axis)
		if left == 0 && right == 0 {
			c.PutI16(a+axisCalibMin, min)
			c.PutI16(a+axisCalibCenter, center)
			c.PutI16(a+axisCalibMax, max)
			return
		}
		c.applyAxisWindow(axis, min, max, left, right)
	}
	apply(p.OutputAxis())
	if bothSlots {
		apply(p.RawAxis())
	}
	return nil
}

// SetInverted sets or clears the per-axis Inverted flag on the pedal's output
// slot and, when bothSlots is set, its raw slot. The firmware uses this flag to
// map a decreasing sensor count to "pressed" instead of "released".
func (c *Config) SetInverted(p Pedal, inverted, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("invert: invalid pedal %d", p)
	}
	c.SetAxisInverted(p.OutputAxis(), inverted)
	if bothSlots {
		c.SetAxisInverted(p.RawAxis(), inverted)
	}
	return nil
}

func (c *Config) SetCurve(p Pedal, points []float64, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("curve: invalid pedal %d", p)
	}
	curve, err := EncodeCurve(points)
	if err != nil {
		return err
	}
	apply := func(axis int) {
		a := AxisOffset(axis) + axisCurve
		for i, v := range curve {
			c.b[a+i] = byte(v)
		}
	}
	apply(p.OutputAxis())
	if bothSlots {
		apply(p.RawAxis())
	}
	return nil
}

// AxisResponseBase returns the un-deadbanded calibration range for an axis.
// The response window is expressed as a percentage of this range.
func (c *Config) AxisResponseBase(index int) (int16, int16) {
	oldMin, oldMax := c.AxisOldCalibration(index)
	curMin, _, curMax := c.AxisCalibration(index)
	if auxAbs(int32(curMax)-int32(curMin)) == 0 {
		return oldMin, oldMax
	}
	left, right := c.AxisDeadbands(index)
	// old_calib_* is the base only when the live calibration is exactly what
	// applying the stored window to it produces. A stale base (for example
	// after an app version that wrote calib without updating old, or a
	// factory sentinel) is ignored so the window never compounds.
	if c.axisMatchesWindow(oldMin, oldMax, curMin, curMax, left, right) {
		return oldMin, oldMax
	}
	return curMin, curMax
}

func (c *Config) axisMatchesWindow(baseMin, baseMax, curMin, curMax int16, left, right uint8) bool {
	span := int32(baseMax) - int32(baseMin)
	if span < CalibrationMinSpan || curMax <= curMin {
		return false
	}
	lo := int32(baseMin) + int32(float64(span)*float64(left)/100)
	hi := int32(baseMax) - int32(float64(span)*float64(right)/100)
	return auxAbs(lo-int32(curMin)) <= 1 && auxAbs(hi-int32(curMax)) <= 1
}

func auxAbs(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// applyAxisWindow writes the effective calibration for a window expressed as
// a percentage of baseMin..baseMax. This mirrors the stock writer:
//
//	calibMin = baseMin + span*left/100
//	calibMax = baseMax - span*right/100
//	calibCenter = floor((calibMin+calibMax)/2)
//
// and is the reason the window takes effect immediately through *_pf.
func (c *Config) applyAxisWindow(axis int, baseMin, baseMax int16, left, right uint8) {
	a := AxisOffset(axis)
	c.PutI16(a+axisOldCalibMin, baseMin)
	c.PutI16(a+axisOldCalibMax, baseMax)

	lo, hi := baseMin, baseMax
	span := int32(baseMax) - int32(baseMin)
	if span > 0 {
		lo = clampToInt16(int32(baseMin) + int32(float64(span)*float64(left)/100))
		hi = clampToInt16(int32(baseMax) - int32(float64(span)*float64(right)/100))
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	if lo == hi {
		if hi < math.MaxInt16 {
			hi++
		} else if lo > math.MinInt16 {
			lo--
		}
	}
	c.PutI16(a+axisCalibMin, lo)
	c.PutI16(a+axisCalibCenter, calibrationCenter(lo, hi))
	c.PutI16(a+axisCalibMax, hi)
}

func (c *Config) SetDeadbands(p Pedal, left, right uint8, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("deadband: invalid pedal %d", p)
	}
	if int(left)+int(right) >= 100 {
		return fmt.Errorf("deadband: left+right must be < 100 (got %d+%d)", left, right)
	}
	apply := func(axis int) {
		// Resolve the base with the *current* window bytes before storing the
		// new window, so changing or clearing a window never compounds.
		baseMin, baseMax := c.AxisResponseBase(axis)
		a := AxisOffset(axis)
		c.b[a+axisLeftDeadband] = left
		c.b[a+axisRightDeadband] = right
		c.applyAxisWindow(axis, baseMin, baseMax, left, right)
	}
	apply(p.OutputAxis())
	if bothSlots {
		apply(p.RawAxis())
	}
	return nil
}

// RawPF builds the live payload for a pedal's output slot, with the response
// window removed and the axis mapped to the full int16 range. It is sent when
// calibration starts so the firmware reports full-scale travel (-32767..32767)
// instead of the previously shrunk calibration, making every capture start
// from the same reference.
func (c *Config) RawPF(p Pedal) [23]byte {
	return c.RawPFForAxis(p.OutputAxis())
}

// RawPFForAxis builds the live payload for one axis slot, with the response
// window removed, an identity curve, and the axis mapped to the full int16
// range (-32767..32767). Calibration resets both the raw (0/1/2) and output
// (3/4/5) slots so the live joystick reports untempered sensor travel
// regardless of which slot the firmware follows, and a previous (narrow)
// calibration cannot clamp the pedal to its already-saved min/max.
func (c *Config) RawPFForAxis(axis int) [23]byte {
	tmp := c.Clone()
	a := AxisOffset(axis)
	const fullMin, fullMax int16 = -32767, 32767
	tmp.PutI16(a+axisOldCalibMin, fullMin)
	tmp.PutI16(a+axisOldCalibMax, fullMax)
	tmp.PutI16(a+axisCalibMin, fullMin)
	tmp.PutI16(a+axisCalibCenter, 0)
	tmp.PutI16(a+axisCalibMax, fullMax)
	tmp.b[a+axisLeftDeadband] = 0
	tmp.b[a+axisRightDeadband] = 0
	curve, _ := EncodeCurve(IdentityCurve[:])
	for i, v := range curve {
		tmp.b[a+axisCurve+i] = byte(v)
	}
	return tmp.PFForAxis(axis)
}

func (c *Config) SetCurveRaw(p Pedal, curve [CurvePoints]int8, bothSlots bool) error {
	pts := DecodeCurve(curve)
	return c.SetCurve(p, pts[:], bothSlots)
}

// PF returns the 23-byte payload for a *_pf command, using the pedal's output
// slot (3/4/5).
func (c *Config) PF(p Pedal) [23]byte {
	return c.PFForAxis(p.OutputAxis())
}

// PFForAxis returns the 23-byte payload for a *_pf command using the given
// axis slot (0..7).
func (c *Config) PFForAxis(axis int) [23]byte {
	var out [23]byte
	a := AxisOffset(axis)
	curve := c.AxisCurve(axis)
	for i, v := range curve {
		out[i] = byte(v)
	}
	copy(out[11:13], c.b[a+axisOldCalibMin:a+axisOldCalibMin+2])
	copy(out[13:15], c.b[a+axisOldCalibMax:a+axisOldCalibMax+2])
	copy(out[15:17], c.b[a+axisCalibMin:a+axisCalibMin+2])
	copy(out[17:19], c.b[a+axisCalibCenter:a+axisCalibCenter+2])
	copy(out[19:21], c.b[a+axisCalibMax:a+axisCalibMax+2])
	out[21] = c.b[a+axisLeftDeadband]
	out[22] = c.b[a+axisRightDeadband]
	return out
}

// ByteDiff is one changed byte between two configurations.
type ByteDiff struct {
	Offset  int    `json:"offset"`
	Base    byte   `json:"base"`
	Working byte   `json:"working"`
	Field   string `json:"field"`
}

func Diff(base, working *Config) []ByteDiff {
	var out []ByteDiff
	for i := range base.b {
		if base.b[i] != working.b[i] {
			out = append(out, ByteDiff{Offset: i, Base: base.b[i], Working: working.b[i], Field: FieldName(i)})
		}
	}
	return out
}

func FieldName(offset int) string {
	switch offset {
	case offFirmwareVersion:
		return "header.firmwareVersion"
	case offUSBExchange:
		return "header.usbExchange"
	case offVID:
		return "header.vid"
	case offPID:
		return "header.pid"
	}
	for axis := 0; axis < ConfigAxisCount; axis++ {
		a := AxisOffset(axis)
		if offset < a || offset >= a+ConfigAxisStride {
			continue
		}
		rel := offset - a
		switch {
		case rel == axisCalibMin || rel == axisCalibMin+1:
			return fmt.Sprintf("axis%d.calibMin", axis)
		case rel == axisCalibCenter || rel == axisCalibCenter+1:
			return fmt.Sprintf("axis%d.calibCenter", axis)
		case rel == axisCalibMax || rel == axisCalibMax+1:
			return fmt.Sprintf("axis%d.calibMax", axis)
		case rel == axisOldCalibMin || rel == axisOldCalibMin+1:
			return fmt.Sprintf("axis%d.oldCalibMin", axis)
		case rel == axisOldCalibMax || rel == axisOldCalibMax+1:
			return fmt.Sprintf("axis%d.oldCalibMax", axis)
		case rel >= axisCurve && rel < axisCurve+CurvePoints:
			return fmt.Sprintf("axis%d.curve[%d]", axis, rel-axisCurve)
		case rel == axisFlags:
			return fmt.Sprintf("axis%d.flags", axis)
		case rel == axisLeftDeadband:
			return fmt.Sprintf("axis%d.leftDeadband", axis)
		case rel == axisRightDeadband:
			return fmt.Sprintf("axis%d.rightDeadband", axis)
		}
		return fmt.Sprintf("axis%d.raw+0x%02X", axis, rel)
	}
	return fmt.Sprintf("offset+0x%03X", offset)
}

// ValidateDiff rejects edits outside the fields this app is allowed to touch.
func ValidateDiff(diffs []ByteDiff) error {
	for _, d := range diffs {
		axis, rel, ok := locateAxis(d.Offset)
		if !ok {
			return fmt.Errorf("%w: refusing to write %s (offset 0x%03X)", ErrInvalidConfig, d.Field, d.Offset)
		}
		// The flags byte may change only through the Inverted bit; every other
		// flag (OutEnabled, IsCentered, Function, Filter) is preserved.
		if rel == axisFlags {
			if (d.Base^d.Working)&^axisFlagInverted != 0 {
				return fmt.Errorf("%w: refusing to write axis%d.%s (only the inverted bit may change)", ErrInvalidConfig, axis, d.Field)
			}
			continue
		}
		allowed := (rel >= axisCalibMin && rel <= axisOldCalibMax+1) ||
			(rel >= axisCurve && rel < axisCurve+CurvePoints) ||
			rel == axisLeftDeadband || rel == axisRightDeadband
		if !allowed {
			return fmt.Errorf("%w: refusing to write axis%d.%s (offset 0x%03X)", ErrInvalidConfig, axis, d.Field, d.Offset)
		}
	}
	return nil
}

func locateAxis(offset int) (axis, rel int, ok bool) {
	for i := 0; i < ConfigAxisCount; i++ {
		a := AxisOffset(i)
		if offset >= a && offset < a+ConfigAxisStride {
			return i, offset - a, true
		}
	}
	return 0, 0, false
}

// ChangedPedals returns the physical pedals whose raw or paired slot changed.
func ChangedPedals(diffs []ByteDiff) map[Pedal]bool {
	out := map[Pedal]bool{}
	for _, d := range diffs {
		axis, _, ok := locateAxis(d.Offset)
		if !ok {
			continue
		}
		if axis < 6 {
			out[Pedal(axis%3)] = true
		}
	}
	return out
}

// DefaultConfig builds a synthetic blob for the simulator and tests only.
func DefaultConfig() *Config {
	c := &Config{b: make([]byte, ConfigSize)}
	c.PutU16(offFirmwareVersion, 2000)
	c.PutU16(offFirmwareSub, 2000)
	copy(c.b[offDeviceName:offDeviceName+29], "SIMSONN Plus X (simulator)")
	c.b[offUSBExchange] = 2
	c.PutU16(offVID, VendorID)
	c.PutU16(offPID, ProductPlusX)
	curve, _ := EncodeCurve(IdentityCurve[:])
	for i := 0; i < ConfigAxisCount; i++ {
		a := AxisOffset(i)
		lo, ctr, hi := int16(-32767), int16(0), int16(32767)
		if i >= 3 && i < 6 {
			// The simulator produces 1200..31200 counts on the output axes;
			// this is still a synthetic blob and is never written to real
			// hardware. Raw axes keep the stock "unused" sentinel.
			lo, ctr, hi = 1200, 16200, 31200
		}
		c.PutI16(a+axisCalibMin, lo)
		c.PutI16(a+axisCalibCenter, ctr)
		c.PutI16(a+axisCalibMax, hi)
		c.PutI16(a+axisOldCalibMin, lo)
		c.PutI16(a+axisOldCalibMax, hi)
		for j := 0; j < CurvePoints; j++ {
			c.b[a+axisCurve+j] = byte(curve[j])
		}
		c.b[a+axisSourceMain] = 0xFF
		c.b[a+axisDivider] = 50
		c.b[a+axisI2C] = 72
		c.b[a+axisPrescaler] = 100
		if i < 6 {
			c.b[a+axisLeftDeadband] = 5
			c.b[a+axisRightDeadband] = 5
		}
	}
	for i := 0; i < 3; i++ {
		a := AxisOffset(i + 3)
		c.b[a+axisFlags] = 0x01 // OutEnabled
		c.b[a+axisSourceMain] = byte(i)
	}
	return c
}
