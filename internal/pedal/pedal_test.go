package pedal

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	hid "github.com/sstallion/go-hid"
)

func TestDefaultConfigShape(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.Bytes()) != ConfigSize {
		t.Fatalf("config size = %d, want %d", len(cfg.Bytes()), ConfigSize)
	}
	if err := cfg.Validate(PlusXFamilyPIDs); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
	if got := cfg.AxisCurve(0); got != [CurvePoints]int8{-100, -80, -60, -40, -20, 0, 20, 40, 60, 80, 100} {
		t.Fatalf("unexpected identity curve: %v", got)
	}
	if got := AxisOffset(7); got != 0x1AC {
		t.Fatalf("axis 7 offset = 0x%X, want 0x1AC", got)
	}
	if got := cfg.AxisSourceMain(4); got != 1 {
		t.Fatalf("axis 4 source = %d, want 1", got)
	}
}

func TestCurveEncoding(t *testing.T) {
	c, err := EncodeCurve([]float64{0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100})
	if err != nil {
		t.Fatal(err)
	}
	if c[0] != -100 || c[5] != 0 || c[10] != 100 {
		t.Fatalf("unexpected encoded curve: %v", c)
	}
	p := DecodeCurve(c)
	if p[0] != 0 || p[5] != 50 || p[10] != 100 {
		t.Fatalf("unexpected decoded curve: %v", p)
	}
	if got := CurveAt(c, 25); got != 25 {
		t.Fatalf("curve at 25 = %v, want 25", got)
	}
	if _, err := EncodeCurve([]float64{1, 2}); err == nil {
		t.Fatal("expected point-count error")
	}
}

func TestPFPayload(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetCurve(Throttle, []float64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCalibration(Throttle, 100, 200, 300, true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetDeadbands(Throttle, 7, 9, true); err != nil {
		t.Fatal(err)
	}
	pf := cfg.PF(Throttle)
	if len(pf) != 23 {
		t.Fatalf("payload length = %d", len(pf))
	}
	if int8(pf[0]) != -100 || int8(pf[10]) != -80 {
		t.Fatalf("curve bytes wrong: % X", pf[:11])
	}
	if got := int16(binary.LittleEndian.Uint16(pf[15:17])); got != 114 {
		t.Fatalf("min = %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[17:19])); got != 198 {
		t.Fatalf("center = %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[19:21])); got != 282 {
		t.Fatalf("max = %d", got)
	}
	if pf[21] != 7 || pf[22] != 9 {
		t.Fatalf("deadbands = %d/%d", pf[21], pf[22])
	}
}

func TestCalibrationRecorderRejectsClippedCapture(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	for _, v := range []int16{-32662, -32662, -32662, 31128, 31128, 31128} {
		o.Pedals[0].A = v
		o.Pedals[0].B = v
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAngle), int(SourceAngle), int(SourceAngle)})
	if !res[0].Suspect || res[0].Warning == "" {
		t.Fatalf("expected clipped capture to be flagged: %+v", res[0])
	}
}

func TestLiveJoystickIsAlreadyNormalized(t *testing.T) {
	cfg := DefaultConfig()
	a := AxisOffset(Throttle.OutputAxis())
	// A small raw sensor range, as seen with a load cell.
	cfg.PutI16(a+axisCalibMin, 5000)
	cfg.PutI16(a+axisCalibCenter, 7500)
	cfg.PutI16(a+axisCalibMax, 10000)
	cfg.PutI16(a+axisOldCalibMin, 5000)
	cfg.PutI16(a+axisOldCalibMax, 10000)
	cfg.b[a+axisLeftDeadband] = 0
	cfg.b[a+axisRightDeadband] = 0

	s := &Session{
		working: cfg,
		info:    DeviceInfo{LiveSource: "joystick"},
		sources: [PedalCount]ValueSource{SourceAngle, SourceAngle, SourceAngle},
	}
	for v, want := range map[int16]float64{-32767: 0, 0: 50, 32767: 100} {
		s.last = Output{}
		s.last.Pedals[0].A = v
		got := s.Live().Pedals[0]
		if math.Abs(got.RawPercent-want) > 0.01 || math.Abs(got.OutPercent-want) > 0.01 {
			t.Fatalf("joystick %d = %.2f/%.2f, want %.2f", v, got.RawPercent, got.OutPercent, want)
		}
	}
}

func TestLiveRawUsesAxisCalibration(t *testing.T) {
	cfg := DefaultConfig()
	a := AxisOffset(Throttle.OutputAxis())
	cfg.PutI16(a+axisCalibMin, 5000)
	cfg.PutI16(a+axisCalibCenter, 7500)
	cfg.PutI16(a+axisCalibMax, 10000)
	cfg.PutI16(a+axisOldCalibMin, 5000)
	cfg.PutI16(a+axisOldCalibMax, 10000)
	cfg.b[a+axisLeftDeadband] = 0
	cfg.b[a+axisRightDeadband] = 0

	s := &Session{
		working: cfg,
		info:    DeviceInfo{LiveSource: "raw"},
		sources: [PedalCount]ValueSource{SourceAngle, SourceAngle, SourceAngle},
	}
	s.last = Output{}
	s.last.Pedals[0].A = 7500
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-50) > 0.01 {
		t.Fatalf("raw percent = %.2f, want 50", got)
	}

	// A full-range calibration is valid and must not be treated as the unused
	// sentinel.
	cfg.PutI16(a+axisCalibMin, -32767)
	cfg.PutI16(a+axisCalibCenter, 0)
	cfg.PutI16(a+axisCalibMax, 32767)
	cfg.PutI16(a+axisOldCalibMin, -32767)
	cfg.PutI16(a+axisOldCalibMax, 32767)
	s.last.Pedals[0].A = 0
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-50) > 0.01 {
		t.Fatalf("full-range raw percent = %.2f, want 50", got)
	}
}

func TestApplyCalibrationSkipsClippedCapture(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	results := [PedalCount]CalibrationResult{
		{Pedal: Throttle, Min: -32662, Center: -767, Max: 31128, Span: 63790, Moved: true, Suspect: true},
	}
	if _, err := s.ApplyCalibration(results, false); err == nil {
		t.Fatal("expected clipped capture to be rejected")
	}
	if s.State().Dirty {
		t.Fatal("clipped capture must not modify the working config")
	}
}

func TestApplyCalibrationPushesLivePF(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	results := [PedalCount]CalibrationResult{
		{Pedal: Throttle, Min: 5000, Center: 7500, Max: 10000, Span: 5000, Moved: true},
	}
	applied, err := s.ApplyCalibration(results, false)
	if err != nil || applied != 1 {
		t.Fatalf("apply = %d, %v", applied, err)
	}
	if !s.State().Dirty {
		t.Fatal("expected working config to change")
	}
}

func TestApplyCalibrationWritesBothSlots(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetDeadbands(Brake, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	var results [PedalCount]CalibrationResult
	results[Brake] = CalibrationResult{Pedal: Brake, Min: -22852, Center: -18066, Max: -13280, Span: 9572, Moved: true}
	if _, err := s.ApplyCalibration(results, false); err != nil {
		t.Fatal(err)
	}
	a := s.State().Config.Axes
	if a[Brake.RawAxis()].CalibMin != -22852 || a[Brake.RawAxis()].CalibMax != -13280 {
		t.Fatalf("raw slot = %d..%d, want -22852..-13280", a[Brake.RawAxis()].CalibMin, a[Brake.RawAxis()].CalibMax)
	}
	if a[Brake.OutputAxis()].CalibMin != -22852 || a[Brake.OutputAxis()].CalibMax != -13280 {
		t.Fatalf("output slot = %d..%d, want -22852..-13280", a[Brake.OutputAxis()].CalibMin, a[Brake.OutputAxis()].CalibMax)
	}
}

func TestParseOutput(t *testing.T) {
	r := make([]byte, 64)
	r[0] = ReportIDCommand
	copy(r[1:], "OUT")
	r[4] = 3
	r[5] = 9
	for i := 0; i < 3; i++ {
		off := OutputRecordBase + i*OutputRecordStride
		binary.LittleEndian.PutUint16(r[off:off+2], uint16(int16(100+i*10)))
		r[off+2] = byte(i)
		binary.LittleEndian.PutUint16(r[off+3:off+5], uint16(int16(200+i*10)))
	}
	o, err := ParseOutput(r)
	if err != nil {
		t.Fatal(err)
	}
	if o.Seq != 9 || o.Pedals[0].A != 100 || o.Pedals[1].A != 110 || o.Pedals[2].B != 220 {
		t.Fatalf("parsed output wrong: %+v", o)
	}
}

func TestValidateDiffRejectsHeader(t *testing.T) {
	base := DefaultConfig()
	working := base.Clone()
	working.b[offUSBExchange] = 5
	diff := Diff(base, working)
	if len(diff) != 1 {
		t.Fatalf("diff length = %d", len(diff))
	}
	if err := ValidateDiff(diff); err == nil {
		t.Fatal("expected header edit to be rejected")
	}
	working = base.Clone()
	_ = working.SetCurve(Brake, IdentityCurve[:], true)
	if err := ValidateDiff(Diff(base, working)); err != nil {
		t.Fatalf("curve edit should be allowed: %v", err)
	}
}

func TestCRC32MatchesZlib(t *testing.T) {
	if got := crc32.ChecksumIEEE([]byte("123456789")); got != 0xCBF43926 {
		t.Fatalf("crc = 0x%08X", got)
	}
}

func TestSessionSimCalibrateSave(t *testing.T) {
	s, err := OpenSession(SessionOptions{
		Open:      OpenOptions{Sim: true},
		BackupDir: t.TempDir(),
		PollHz:    100,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.StartPolling()
	if err := s.StartCalibration(); err != nil {
		t.Fatal(err)
	}
	// Give the settle window time, then move the virtual pedals.
	time.Sleep(CalibrationSettle + 100*time.Millisecond)
	for p := 0; p < 3; p++ {
		for _, v := range []float64{0.05, 0.5, 0.95} {
			if err := s.SetSimPedal(Pedal(p), v); err != nil {
				t.Fatal(err)
			}
			time.Sleep(35 * time.Millisecond)
		}
		if err := s.SetSimPedal(Pedal(p), 0.9); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(120 * time.Millisecond)
	results, err := s.FinishCalibration()
	if err != nil {
		t.Fatal(err)
	}
	for p, r := range results {
		if !r.Moved {
			t.Fatalf("pedal %d did not register movement: %+v", p, r)
		}
	}
	applied, err := s.ApplyCalibration(results, true)
	if err != nil || applied != 3 {
		t.Fatalf("apply = %d, %v", applied, err)
	}
	if !s.State().Dirty {
		t.Fatal("expected dirty state")
	}
	res, err := s.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verified || res.Uncertain {
		t.Fatalf("save result: %+v", res)
	}
	if s.State().Dirty {
		t.Fatal("expected clean state after verified save")
	}
}

func TestSessionSimUncertainSave(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetCurve(Throttle, []float64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSimFault(FaultSaveTimeout); err != nil {
		t.Fatal(err)
	}
	res, err := s.Save(context.Background())
	if err == nil {
		t.Fatal("expected save error")
	}
	if !res.Uncertain {
		t.Fatalf("expected uncertain result: %+v", res)
	}
	if !s.State().Dirty {
		t.Fatal("pending edits must survive an uncertain save")
	}
}

func TestDiagnosticBundle(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	name, data, err := s.DiagnosticBundle("test")
	if err != nil {
		t.Fatal(err)
	}
	if name == "" || len(data) == 0 {
		t.Fatal("empty bundle")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range zr.File {
		if f.Name == "config.bin" {
			found = true
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			if len(b) != ConfigSize {
				t.Fatalf("config.bin length = %d", len(b))
			}
		}
	}
	if !found {
		t.Fatal("config.bin missing from bundle")
	}
}

func TestBackupWritten(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected .bin and .json backups, got %v", entries)
	}
}

func TestCalibrationAutoSource(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	for _, ab := range [][2]int16{{100, 100}, {100, 100}, {100, 100}, {200, 400}, {150, 300}, {150, 300}} {
		o.Pedals[0].A = ab[0]
		o.Pedals[0].B = ab[1]
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAuto), int(SourceAuto), int(SourceAuto)})
	if res[0].Source != SourcePressure {
		t.Fatalf("auto source = %v, want pressure", res[0].Source)
	}
	if res[0].Min != 100 || res[0].Max != 300 {
		t.Fatalf("auto calibration = %+v", res[0])
	}
}

func TestFrameLayouts(t *testing.T) {
	f := ConfigReadFrame(7)
	if f[0] != ReportIDConfigRead || f[1] != 7 {
		t.Fatalf("config read frame: % X", f[:4])
	}
	g := CFG1Frame(2, 0x11223344, 1100, []byte{0xAA, 0xBB})
	if string(g[1:5]) != "CFG1" || g[5] != 2 {
		t.Fatalf("CFG1 header: % X", g[:8])
	}
	if got := binary.LittleEndian.Uint32(g[8:12]); got != 0x11223344 {
		t.Fatalf("CFG1 crc = 0x%08X", got)
	}
	if got := binary.LittleEndian.Uint16(g[12:14]); got != 1100 {
		t.Fatalf("CFG1 end = %d", got)
	}
	if g[14] != 0xAA || g[15] != 0xBB {
		t.Fatalf("CFG1 payload: % X", g[14:17])
	}
	c := CommandFrame("t_pf", []byte{1, 2, 3})
	if c[0] != ReportIDCommand || string(c[1:5]) != "t_pf" || c[5] != 1 {
		t.Fatalf("command frame: % X", c[:7])
	}
}

type fakeHID struct {
	versions []byte
	lastSeq  byte
}

func (f *fakeHID) Write(p []byte) (int, error) {
	if len(p) >= 14 {
		f.versions = append(f.versions, p[12])
		f.lastSeq = p[13]
	}
	return len(p), nil
}

func (f *fakeHID) ReadWithTimeout(buf []byte, d time.Duration) (int, error) {
	if len(f.versions) == 0 || f.versions[len(f.versions)-1] != 2 {
		time.Sleep(d)
		return 0, hid.ErrTimeout
	}
	r := make([]byte, 64)
	r[0] = ReportIDCommand
	copy(r[1:4], "OUT")
	r[4] = 2
	r[5] = f.lastSeq
	off := OutputRecordBase
	binary.LittleEndian.PutUint16(r[off:off+2], uint16(int16(1234)))
	binary.LittleEndian.PutUint16(r[off+3:off+5], uint16(int16(5678)))
	copy(buf, r)
	return len(r), nil
}

func (f *fakeHID) Close() error                            { return nil }
func (f *fakeHID) GetReportDescriptor([]byte) (int, error) { return 0, nil }

func TestReadOutputVersionFallback(t *testing.T) {
	fake := &fakeHID{}
	link := &hidLink{dev: fake, timeout: 750 * time.Millisecond, trace: NewTrace(), reportSize: ReportSize}
	o, err := link.readOutput()
	if err != nil {
		t.Fatal(err)
	}
	if o.Version != 2 || o.Pedals[0].A != 1234 || o.Pedals[0].B != 5678 {
		t.Fatalf("output = %+v", o)
	}
	if link.outVersion != 2 {
		t.Fatalf("cached version = %d", link.outVersion)
	}
	if _, err := link.readOutput(); err != nil {
		t.Fatal(err)
	}
	want := []byte{3, 2, 2}
	if len(fake.versions) != len(want) {
		t.Fatalf("versions = %v, want %v", fake.versions, want)
	}
	for i := range want {
		if fake.versions[i] != want[i] {
			t.Fatalf("versions = %v, want %v", fake.versions, want)
		}
	}
}

func TestCalibrationCenterFloor(t *testing.T) {
	if got := calibrationCenter(-3973, 19712); got != 7869 {
		t.Fatalf("positive-range center = %d, want 7869", got)
	}
	if got := calibrationCenter(-19837, -12590); got != -16214 {
		t.Fatalf("negative-range center = %d, want -16214", got)
	}
}

func TestCalibrationWritesOutputAxis(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetDeadbands(Throttle, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCalibration(Throttle, 10, 20, 30, false); err != nil {
		t.Fatal(err)
	}
	pf := cfg.PF(Throttle)
	if got := int16(binary.LittleEndian.Uint16(pf[15:17])); got != 10 {
		t.Fatalf("PF min = %d, want 10", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[17:19])); got != 20 {
		t.Fatalf("PF center = %d, want 20", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[19:21])); got != 30 {
		t.Fatalf("PF max = %d, want 30", got)
	}
	rawMin, _, _ := cfg.AxisCalibration(Throttle.RawAxis())
	if rawMin == 10 {
		t.Fatal("raw axis should not be written when bothSlots is false")
	}
}

func TestParseJoystickReport(t *testing.T) {
	o, ok := parseJoystickReport([]byte{0x01, 0x01, 0x80, 0xEB, 0x7E, 0x13, 0xAE})
	if !ok {
		t.Fatal("expected a valid joystick report")
	}
	if o.Pedals[0].A != -32767 || o.Pedals[1].A != 32491 || o.Pedals[2].A != -20973 {
		t.Fatalf("unexpected axes: %d %d %d", o.Pedals[0].A, o.Pedals[1].A, o.Pedals[2].A)
	}
	if _, ok := parseJoystickReport([]byte{0x01, 0x02, 0x03}); ok {
		t.Fatal("short report should be rejected")
	}
}

type fakeTransport struct {
	kind        string
	lastVersion byte
	lastSeq     byte
	lastCmd     string
}

func (f *fakeTransport) Write(p []byte) (int, error) {
	if len(p) >= 14 {
		f.lastVersion = p[12]
		f.lastSeq = p[13]
	}
	if len(p) > 1 {
		n := len(p)
		if n > 16 {
			n = 16
		}
		f.lastCmd = string(p[1:n])
	}
	return len(p), nil
}

func (f *fakeTransport) ReadWithTimeout(buf []byte, d time.Duration) (int, error) {
	if f.kind == "joystick" {
		data := []byte{1, 1, 0x80, 0xeb, 0x7e, 0x13, 0xae}
		copy(buf, data)
		return len(data), nil
	}
	if f.kind == "rawonly" {
		if !strings.HasPrefix(f.lastCmd, "read_raw") {
			return 0, hid.ErrTimeout
		}
		r := make([]byte, 9)
		r[0] = ReportIDCommand
		copy(r[1:3], "OK")
		v0, v1, v2 := int16(-1234), int16(5678), int16(-4321)
		binary.LittleEndian.PutUint16(r[3:5], uint16(v0))
		binary.LittleEndian.PutUint16(r[5:7], uint16(v1))
		binary.LittleEndian.PutUint16(r[7:9], uint16(v2))
		copy(buf, r)
		return len(r), nil
	}
	if f.lastVersion != 2 {
		return 0, hid.ErrTimeout
	}
	r := make([]byte, 64)
	r[0] = ReportIDCommand
	copy(r[1:4], "OUT")
	r[4] = 2
	r[5] = f.lastSeq
	binary.LittleEndian.PutUint16(r[OutputRecordBase:], uint16(int16(1111)))
	binary.LittleEndian.PutUint16(r[OutputRecordBase+3:], uint16(int16(2222)))
	copy(buf, r)
	return len(r), nil
}

func (f *fakeTransport) Close() error                            { return nil }
func (f *fakeTransport) GetReportDescriptor([]byte) (int, error) { return 0, nil }

func TestAutoSwitchToJoystick(t *testing.T) {
	ctl := &fakeTransport{kind: "vendor"}
	joy := &fakeTransport{kind: "joystick"}
	h := &HIDDevice{
		link:     &hidLink{dev: ctl, timeout: 10 * time.Millisecond, reportSize: ReportSize},
		joystick: &joystickReader{dev: joy, timeout: 10 * time.Millisecond},
	}
	var o Output
	for i := 0; i < 4; i++ {
		var err error
		o, err = h.ReadOutput()
		if err != nil {
			t.Fatal(err)
		}
	}
	if h.info.LiveSource != "joystick" {
		t.Fatalf("live source = %q", h.info.LiveSource)
	}
	if o.Pedals[0].A != -32767 || o.Pedals[1].A != 32491 {
		t.Fatalf("joystick output = %+v", o)
	}
}

func TestCalibrationCapturePinsLiveSource(t *testing.T) {
	t.Run("joystick", func(t *testing.T) {
		ctl := &fakeTransport{kind: "vendor"}
		joy := &fakeTransport{kind: "joystick"}
		h := &HIDDevice{
			link:     &hidLink{dev: ctl, timeout: 10 * time.Millisecond, reportSize: ReportSize},
			joystick: &joystickReader{dev: joy, timeout: 10 * time.Millisecond},
			live:     liveJoystick,
		}
		h.SetCalibrationCapture(true)
		for i := 0; i < 4; i++ {
			o, err := h.ReadOutput()
			if err != nil {
				t.Fatal(err)
			}
			if o.Pedals[0].A != -32767 || o.Pedals[1].A != 32491 {
				t.Fatalf("calibration sample = %+v, want joystick", o.Pedals)
			}
			if h.info.LiveSource != "joystick" {
				t.Fatalf("live source = %q, want joystick", h.info.LiveSource)
			}
		}
	})

	t.Run("raw", func(t *testing.T) {
		ctl := &fakeTransport{kind: "rawonly"}
		joy := &fakeTransport{kind: "joystick"}
		h := &HIDDevice{
			link:     &hidLink{dev: ctl, timeout: 10 * time.Millisecond, reportSize: ReportSize},
			joystick: &joystickReader{dev: joy, timeout: 10 * time.Millisecond},
		}
		h.SetCalibrationCapture(true)
		for i := 0; i < 3; i++ {
			o, err := h.ReadOutput()
			if err != nil {
				t.Fatal(err)
			}
			if o.Pedals[0].A != -1234 || o.Pedals[1].A != 5678 || o.Pedals[2].A != -4321 {
				t.Fatalf("calibration sample = %+v, want read_raw values", o.Pedals)
			}
			if h.info.LiveSource != "raw" {
				t.Fatalf("live source = %q, want raw", h.info.LiveSource)
			}
		}
	})
}

func TestCalibrationCapturePrefersRawOverStaticVendor(t *testing.T) {
	ctl := &fakeTransport{kind: "rawonly"}
	joy := &fakeTransport{kind: "joystick"}
	h := &HIDDevice{
		link:         &hidLink{dev: ctl, timeout: 10 * time.Millisecond, reportSize: ReportSize},
		joystick:     &joystickReader{dev: joy, timeout: 10 * time.Millisecond},
		live:         liveVendor,
		vendorStatic: 3,
	}
	h.SetCalibrationCapture(true)
	if h.live != liveRaw {
		t.Fatalf("live source = %d, want raw", h.live)
	}
	o, err := h.ReadOutput()
	if err != nil {
		t.Fatal(err)
	}
	if o.Pedals[0].A != -1234 || o.Pedals[1].A != 5678 {
		t.Fatalf("calibration sample = %+v, want read_raw values", o.Pedals)
	}
}

func TestSessionFallsBackToLegacySave(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetCurve(Throttle, []float64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSimFault(FaultCFG1Unsupported); err != nil {
		t.Fatal(err)
	}
	res, err := s.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verified || !res.Legacy {
		t.Fatalf("expected verified legacy save, got %+v", res)
	}
	if s.State().Dirty {
		t.Fatal("expected clean state after legacy save")
	}
}

func TestDeadbandWindow(t *testing.T) {
	cases := []struct {
		pct         float64
		left, right uint8
		want        float64
	}{
		{5, 10, 10, 0},
		{10, 10, 10, 0},
		{50, 10, 10, 50},
		{90, 10, 10, 100},
		{95, 10, 10, 100},
		{50, 0, 0, 50},
	}
	for _, c := range cases {
		if got := applyDeadband(c.pct, c.left, c.right); got != c.want {
			t.Fatalf("applyDeadband(%v, %d, %d) = %v, want %v", c.pct, c.left, c.right, got, c.want)
		}
	}
}

func TestSetDeadbandWindow(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetDeadbandWindow(Throttle, 10, 90, false); err != nil {
		t.Fatal(err)
	}
	a := s.State().Config.Axes[Throttle.OutputAxis()]
	if a.LeftDeadband != 10 || a.RightDeadband != 10 {
		t.Fatalf("deadbands = %d/%d, want 10/10", a.LeftDeadband, a.RightDeadband)
	}
	if err := s.SetDeadbandWindow(Throttle, 90, 90, false); err == nil {
		t.Fatal("expected invalid window error")
	}
}

func TestDeadbandShrinksCalibration(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetDeadbands(Throttle, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCalibration(Throttle, -1000, 0, 1000, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetDeadbands(Throttle, 10, 10, false); err != nil {
		t.Fatal(err)
	}
	lo, ctr, hi := cfg.AxisCalibration(Throttle.OutputAxis())
	if lo != -800 || ctr != 0 || hi != 800 {
		t.Fatalf("calibration = %d,%d,%d, want -800,0,800", lo, ctr, hi)
	}
	// Reapplying the same window must not compound.
	if err := cfg.SetDeadbands(Throttle, 10, 10, false); err != nil {
		t.Fatal(err)
	}
	lo, _, hi = cfg.AxisCalibration(Throttle.OutputAxis())
	if lo != -800 || hi != 800 {
		t.Fatalf("reapplied calibration = %d..%d, want -800..800", lo, hi)
	}
	// The base range survives, so clearing the window restores it.
	if err := cfg.SetDeadbands(Throttle, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	lo, _, hi = cfg.AxisCalibration(Throttle.OutputAxis())
	if lo != -1000 || hi != 1000 {
		t.Fatalf("cleared calibration = %d..%d, want -1000..1000", lo, hi)
	}
	pf := cfg.PF(Throttle)
	if got := int16(binary.LittleEndian.Uint16(pf[15:17])); got != -1000 {
		t.Fatalf("PF min = %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[19:21])); got != 1000 {
		t.Fatalf("PF max = %d", got)
	}
}

func TestCalibrationKeepsWindow(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetDeadbands(Throttle, 20, 20, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCalibration(Throttle, -1000, 0, 1000, false); err != nil {
		t.Fatal(err)
	}
	lo, ctr, hi := cfg.AxisCalibration(Throttle.OutputAxis())
	if lo != -600 || ctr != 0 || hi != 600 {
		t.Fatalf("calibration = %d,%d,%d, want -600,0,600", lo, ctr, hi)
	}
	oldLo, oldHi := cfg.AxisOldCalibration(Throttle.OutputAxis())
	if oldLo != -1000 || oldHi != 1000 {
		t.Fatalf("old calibration = %d..%d, want -1000..1000", oldLo, oldHi)
	}
}

func TestAxisResponseBaseIgnoresStaleSentinel(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetDeadbands(Throttle, 5, 5, false); err != nil {
		t.Fatal(err)
	}
	a := AxisOffset(Throttle.OutputAxis())
	cfg.PutI16(a+axisOldCalibMin, -32767)
	cfg.PutI16(a+axisOldCalibMax, 32767)
	cfg.PutI16(a+axisCalibMin, 1200)
	cfg.PutI16(a+axisCalibCenter, 16200)
	cfg.PutI16(a+axisCalibMax, 31200)
	lo, hi := cfg.AxisResponseBase(Throttle.OutputAxis())
	if lo != 1200 || hi != 31200 {
		t.Fatalf("stale base = %d..%d, want 1200..31200", lo, hi)
	}

	// A consistent full-scale base plus a 10% window stays valid.
	cfg.PutI16(a+axisOldCalibMin, -32767)
	cfg.PutI16(a+axisOldCalibMax, 32767)
	cfg.PutI16(a+axisCalibMin, -26214)
	cfg.PutI16(a+axisCalibCenter, 0)
	cfg.PutI16(a+axisCalibMax, 26214)
	cfg.b[a+axisLeftDeadband] = 10
	cfg.b[a+axisRightDeadband] = 10
	lo, hi = cfg.AxisResponseBase(Throttle.OutputAxis())
	if lo != -32767 || hi != 32767 {
		t.Fatalf("full-scale base = %d..%d, want -32767..32767", lo, hi)
	}
}

func TestSavePersistsDeadbandWindow(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetDeadbandWindow(Throttle, 10, 90, false); err != nil {
		t.Fatal(err)
	}
	res, err := s.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verified {
		t.Fatalf("save not verified: %+v", res)
	}
	a := s.State().Config.Axes[Throttle.OutputAxis()]
	if a.LeftDeadband != 10 || a.RightDeadband != 10 {
		t.Fatalf("deadbands = %d/%d", a.LeftDeadband, a.RightDeadband)
	}
	lo := s.State().Config.Axes[Throttle.OutputAxis()].CalibMin
	hi := s.State().Config.Axes[Throttle.OutputAxis()].CalibMax
	if lo >= hi {
		t.Fatalf("calibration = %d..%d", lo, hi)
	}
}

func TestDeadbandOnRealWorldBase(t *testing.T) {
	cfg := DefaultConfig()
	a := AxisOffset(Throttle.OutputAxis())
	// Values from a real Plus X export where old_calib was stale.
	cfg.PutI16(a+axisCalibMin, -5042)
	cfg.PutI16(a+axisCalibCenter, 9163)
	cfg.PutI16(a+axisCalibMax, 23368)
	cfg.PutI16(a+axisOldCalibMin, -5626)
	cfg.PutI16(a+axisOldCalibMax, 21916)
	cfg.b[a+axisLeftDeadband] = 0
	cfg.b[a+axisRightDeadband] = 1
	if err := cfg.SetDeadbands(Throttle, 10, 10, false); err != nil {
		t.Fatal(err)
	}
	lo, ctr, hi := cfg.AxisCalibration(Throttle.OutputAxis())
	if lo != -2201 || ctr != 9163 || hi != 20527 {
		t.Fatalf("calibration = %d,%d,%d, want -2201,9163,20527", lo, ctr, hi)
	}
	oldLo, oldHi := cfg.AxisOldCalibration(Throttle.OutputAxis())
	if oldLo != -5042 || oldHi != 23368 {
		t.Fatalf("old calibration = %d..%d, want -5042..23368", oldLo, oldHi)
	}
	pf := cfg.PF(Throttle)
	if got := int16(binary.LittleEndian.Uint16(pf[15:17])); got != -2201 {
		t.Fatalf("PF min = %d, want -2201", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[19:21])); got != 20527 {
		t.Fatalf("PF max = %d, want 20527", got)
	}
}

func TestRawPFRemovesCurveAndWindow(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetCalibration(Throttle, -1000, 0, 1000, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCurve(Throttle, []float64{0, 20, 30, 40, 45, 50, 55, 60, 70, 80, 100}, false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetDeadbands(Throttle, 20, 20, false); err != nil {
		t.Fatal(err)
	}
	pf := cfg.RawPF(Throttle)
	if pf[0] != 0x9C || pf[5] != 0 || pf[10] != 0x64 {
		t.Fatalf("raw curve = % X, want identity", pf[:11])
	}
	if pf[21] != 0 || pf[22] != 0 {
		t.Fatalf("raw deadbands = %d/%d, want 0/0", pf[21], pf[22])
	}
	if got := int16(binary.LittleEndian.Uint16(pf[15:17])); got != -32767 {
		t.Fatalf("raw min = %d, want -32767", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pf[19:21])); got != 32767 {
		t.Fatalf("raw max = %d, want 32767", got)
	}
}

func TestRawPFResetsRawAndOutputSlots(t *testing.T) {
	// A previous calibration wrote the narrow range to BOTH slots (ApplyCalibration
	// forces bothSlots=true). On recalibration the raw slot must also be reset to
	// full range, or the pedal stays clamped to the already-saved min/max.
	cfg := DefaultConfig()
	if err := cfg.SetDeadbands(Throttle, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCalibration(Throttle, 5000, 10000, 15000, true); err != nil {
		t.Fatal(err)
	}

	outPF := cfg.RawPF(Throttle)
	if got := int16(binary.LittleEndian.Uint16(outPF[15:17])); got != -32767 {
		t.Fatalf("output slot raw min = %d, want -32767", got)
	}
	if got := int16(binary.LittleEndian.Uint16(outPF[19:21])); got != 32767 {
		t.Fatalf("output slot raw max = %d, want 32767", got)
	}

	rawPF := cfg.RawPFForAxis(Throttle.RawAxis())
	if got := int16(binary.LittleEndian.Uint16(rawPF[15:17])); got != -32767 {
		t.Fatalf("raw slot raw min = %d, want -32767", got)
	}
	if got := int16(binary.LittleEndian.Uint16(rawPF[19:21])); got != 32767 {
		t.Fatalf("raw slot raw max = %d, want 32767", got)
	}

	// PFForAxis still reports the stored (narrow) calibration so the restore
	// path can put the real range back.
	restore := cfg.PFForAxis(Throttle.RawAxis())
	if got := int16(binary.LittleEndian.Uint16(restore[15:17])); got != 5000 {
		t.Fatalf("raw slot stored min = %d, want 5000", got)
	}
	if got := int16(binary.LittleEndian.Uint16(restore[19:21])); got != 15000 {
		t.Fatalf("raw slot stored max = %d, want 15000", got)
	}
}

type fakeLegacyHID struct {
	cfg     []byte
	writes  []int
	ackSeq  int
	readSeq int
}

func (f *fakeLegacyHID) Write(p []byte) (int, error) {
	if len(p) < 2 {
		return len(p), nil
	}
	switch p[0] {
	case ReportIDConfigWrite:
		f.writes = append(f.writes, int(p[1]))
		f.ackSeq = int(p[1]) + 1
	case ReportIDConfigRead:
		f.readSeq = int(p[1])
	}
	return len(p), nil
}

func (f *fakeLegacyHID) ReadWithTimeout(buf []byte, d time.Duration) (int, error) {
	if f.ackSeq > 0 {
		buf[0] = ReportIDConfigWrite
		buf[1] = byte(f.ackSeq)
		f.ackSeq = 0
		return 2, nil
	}
	if f.readSeq >= 1 && f.readSeq <= ConfigChunkCount {
		seq := f.readSeq
		f.readSeq = 0
		buf[0] = ReportIDConfigRead
		buf[1] = byte(seq)
		off := (seq - 1) * ConfigChunkSize
		for i := 0; i < ConfigChunkSize; i++ {
			if off+i < len(f.cfg) {
				buf[2+i] = f.cfg[off+i]
			} else {
				buf[2+i] = 0
			}
		}
		return 64, nil
	}
	return 0, hid.ErrTimeout
}

func (f *fakeLegacyHID) Close() error                            { return nil }
func (f *fakeLegacyHID) GetReportDescriptor([]byte) (int, error) { return 0, nil }

func TestLegacySaveSequence(t *testing.T) {
	cfg := DefaultConfig().Bytes()
	fake := &fakeLegacyHID{cfg: cfg}
	link := &hidLink{dev: fake, timeout: 50 * time.Millisecond, trace: NewTrace(), reportSize: ReportSize}
	res, err := link.saveConfigLegacy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Legacy || !res.Verified || res.Chunks != ConfigChunkCount {
		t.Fatalf("legacy result = %+v", res)
	}
	if len(fake.writes) != ConfigChunkCount+1 {
		t.Fatalf("writes = %v", fake.writes)
	}
	for i := 0; i <= ConfigChunkCount; i++ {
		if fake.writes[i] != i {
			t.Fatalf("writes = %v, want 0..%d", fake.writes, ConfigChunkCount)
		}
	}
}

func TestCalibrationDetectsInvertedSensor(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	// Rest sits at the high end (inverted): the count decreases when pressed.
	for _, v := range []int16{30000, 30000, 30000, 5000, 5000, 5000} {
		o.Pedals[0].A = v
		o.Pedals[0].B = v
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAngle), int(SourceAngle), int(SourceAngle)})
	if !res[0].Inverted {
		t.Fatalf("expected inverted sensor to be detected: %+v", res[0])
	}
	if res[0].Min != 5000 || res[0].Max != 30000 {
		t.Fatalf("min/max = %d..%d, want 5000..30000", res[0].Min, res[0].Max)
	}
}

func TestCalibrationDetectsNormalSensor(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	// Rest sits at the low end (normal): the count increases when pressed.
	for _, v := range []int16{5000, 5000, 5000, 30000, 30000, 30000} {
		o.Pedals[0].A = v
		o.Pedals[0].B = v
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAngle), int(SourceAngle), int(SourceAngle)})
	if res[0].Inverted {
		t.Fatalf("expected normal sensor: %+v", res[0])
	}
}

func TestSetInvertedPreservesFlags(t *testing.T) {
	cfg := DefaultConfig()
	a := AxisOffset(Throttle.OutputAxis())
	cfg.b[a+axisFlags] = 0x01 | 0x04 | 0x20 // OutEnabled | IsCentered | Filter
	if err := cfg.SetInverted(Throttle, true, true); err != nil {
		t.Fatal(err)
	}
	if !cfg.AxisInverted(Throttle.OutputAxis()) {
		t.Fatal("output axis should be inverted")
	}
	if !cfg.AxisInverted(Throttle.RawAxis()) {
		t.Fatal("raw axis should be inverted")
	}
	if got := cfg.AxisFlags(Throttle.OutputAxis()); got != 0x01|0x04|0x20|axisFlagInverted {
		t.Fatalf("flags = 0x%02X, want 0x27", got)
	}
	if err := cfg.SetInverted(Throttle, false, true); err != nil {
		t.Fatal(err)
	}
	if got := cfg.AxisFlags(Throttle.OutputAxis()); got != 0x01|0x04|0x20 {
		t.Fatalf("flags after clear = 0x%02X, want 0x25", got)
	}
}

func TestLiveRespectsInvertedFlag(t *testing.T) {
	cfg := DefaultConfig()
	a := AxisOffset(Throttle.OutputAxis())
	cfg.PutI16(a+axisCalibMin, 5000)
	cfg.PutI16(a+axisCalibCenter, 7500)
	cfg.PutI16(a+axisCalibMax, 10000)
	cfg.PutI16(a+axisOldCalibMin, 5000)
	cfg.PutI16(a+axisOldCalibMax, 10000)
	cfg.b[a+axisLeftDeadband] = 0
	cfg.b[a+axisRightDeadband] = 0
	cfg.SetAxisInverted(Throttle.OutputAxis(), true)

	s := &Session{
		working: cfg,
		info:    DeviceInfo{LiveSource: "raw"},
		sources: [PedalCount]ValueSource{SourceAngle, SourceAngle, SourceAngle},
	}
	s.last = Output{}
	s.last.Pedals[0].A = 5000 // rest (lo) -> inverted => 100%
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-100) > 0.01 {
		t.Fatalf("inverted rest percent = %.2f, want 100", got)
	}
	s.last.Pedals[0].A = 10000 // pressed (hi) -> inverted => 0%
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-0) > 0.01 {
		t.Fatalf("inverted pressed percent = %.2f, want 0", got)
	}
}

func TestLiveJoystickRespectsInvertedFlag(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SetAxisInverted(Throttle.OutputAxis(), true)

	s := &Session{
		working: cfg,
		info:    DeviceInfo{LiveSource: "joystick"},
		sources: [PedalCount]ValueSource{SourceAngle, SourceAngle, SourceAngle},
	}
	s.last = Output{}
	s.last.Pedals[0].A = -32767 // rest -> inverted => 100%
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-100) > 0.01 {
		t.Fatalf("inverted joystick rest = %.2f, want 100", got)
	}
	s.last.Pedals[0].A = 32767 // pressed -> inverted => 0%
	if got := s.Live().Pedals[0].RawPercent; math.Abs(got-0) > 0.01 {
		t.Fatalf("inverted joystick pressed = %.2f, want 0", got)
	}
}

func TestSessionSetInverted(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetInverted(Brake, true, true); err != nil {
		t.Fatal(err)
	}
	if !s.State().Dirty {
		t.Fatal("expected dirty state after setting inverted")
	}
	if !s.State().Config.Axes[Brake.OutputAxis()].Inverted {
		t.Fatal("expected brake output axis to be inverted")
	}
	if err := s.SetInverted(Brake, false, true); err != nil {
		t.Fatal(err)
	}
	if s.State().Config.Axes[Brake.OutputAxis()].Inverted {
		t.Fatal("expected brake output axis to be normal after clearing")
	}
}

func TestValidateDiffAllowsInvertedBitOnly(t *testing.T) {
	base := DefaultConfig()
	working := base.Clone()
	if err := working.SetInverted(Throttle, true, true); err != nil {
		t.Fatal(err)
	}
	diff := Diff(base, working)
	if len(diff) != 2 { // raw + output flags bytes
		t.Fatalf("diff length = %d, want 2", len(diff))
	}
	if err := ValidateDiff(diff); err != nil {
		t.Fatalf("set-inverted diff should be allowed: %v", err)
	}

	// Clearing the inverted bit is also allowed.
	base2 := DefaultConfig()
	working2 := base2.Clone()
	if err := working2.SetInverted(Throttle, true, true); err != nil {
		t.Fatal(err)
	}
	if err := working2.SetInverted(Throttle, false, true); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDiff(Diff(base2, working2)); err != nil {
		t.Fatalf("clear-inverted diff should be allowed: %v", err)
	}

	bad := base.Clone()
	a := AxisOffset(Throttle.OutputAxis())
	bad.b[a+axisFlags] ^= 0x01 // toggle OutEnabled
	if err := ValidateDiff(Diff(base, bad)); err == nil {
		t.Fatal("non-inverted flag change should be rejected")
	}
}

func TestApplyCalibrationSetsInvertedFlag(t *testing.T) {
	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var results [PedalCount]CalibrationResult
	results[Brake] = CalibrationResult{Pedal: Brake, Min: -22852, Center: -18066, Max: -13280, Span: 9572, Moved: true, Inverted: true}
	if _, err := s.ApplyCalibration(results, false); err != nil {
		t.Fatal(err)
	}
	if !s.State().Config.Axes[Brake.OutputAxis()].Inverted {
		t.Fatal("expected output axis to be inverted after apply")
	}
	if !s.State().Config.Axes[Brake.RawAxis()].Inverted {
		t.Fatal("expected raw axis to be inverted after apply")
	}
}

// A single spike (or a stale pre-reset sample) must not become a calibration
// end point: only 3-sample medians count.
func TestCalibrationIgnoresSingleSampleSpike(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	for _, v := range []int16{-32767, 5000, 5000, 5000, 20000, 20000, 20000} {
		o.Pedals[0].A = v
		o.Pedals[0].B = v
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAngle), int(SourceAngle), int(SourceAngle)})
	if res[0].Min != 5000 || res[0].Max != 20000 {
		t.Fatalf("min/max = %d..%d, want 5000..20000", res[0].Min, res[0].Max)
	}
	if res[0].Inverted || res[0].DirectionUnknown {
		t.Fatalf("direction = inverted:%v unknown:%v, want normal", res[0].Inverted, res[0].DirectionUnknown)
	}
}

func TestCalibrationMidTravelRestLeavesDirection(t *testing.T) {
	r := NewCalibrationRecorder(time.Now().Add(-time.Second))
	o := Output{}
	// Capture started with the pedal half pressed.
	for _, v := range []int16{15000, 15000, 15000, 5000, 5000, 5000, 25000, 25000, 25000} {
		o.Pedals[0].A = v
		o.Pedals[0].B = v
		r.Add(o, time.Now())
	}
	res := r.Results([PedalCount]int{int(SourceAngle), int(SourceAngle), int(SourceAngle)})
	if !res[0].DirectionUnknown || res[0].Warning == "" {
		t.Fatalf("expected an ambiguous direction: %+v", res[0])
	}

	s, err := OpenSession(SessionOptions{Open: OpenOptions{Sim: true}, BackupDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetInverted(Throttle, true, true); err != nil {
		t.Fatal(err)
	}
	res[0].Inverted = false
	if _, err := s.ApplyCalibration(res, true); err != nil {
		t.Fatal(err)
	}
	if !s.State().Config.Axes[Throttle.OutputAxis()].Inverted {
		t.Fatal("an ambiguous capture must not clear the existing Inverted flag")
	}
}

// queueTransport replays queued joystick reports, like the OS input buffer.
type queueTransport struct{ q [][]byte }

func (f *queueTransport) Write(p []byte) (int, error) { return len(p), nil }
func (f *queueTransport) ReadWithTimeout(buf []byte, d time.Duration) (int, error) {
	if len(f.q) == 0 {
		return 0, hid.ErrTimeout
	}
	n := copy(buf, f.q[0])
	f.q = f.q[1:]
	return n, nil
}
func (f *queueTransport) Close() error                            { return nil }
func (f *queueTransport) GetReportDescriptor([]byte) (int, error) { return 0, nil }

func TestJoystickReturnsNewestQueuedReport(t *testing.T) {
	report := func(x int16) []byte {
		r := make([]byte, 7)
		r[0] = 1
		binary.LittleEndian.PutUint16(r[1:3], uint16(x))
		return r
	}
	q := &queueTransport{}
	for _, x := range []int16{-32767, -32767, 100, 200, 300} {
		q.q = append(q.q, report(x))
	}
	j := &joystickReader{dev: q, timeout: 10 * time.Millisecond}
	o, err := j.read()
	if err != nil {
		t.Fatal(err)
	}
	if o.Pedals[0].A != 300 {
		t.Fatalf("joystick value = %d, want newest (300)", o.Pedals[0].A)
	}
}

// flakyRaw answers read_raw except when told to fail; the joystick always works.
type flakyRaw struct {
	fakeTransport
	fail bool
}

func (f *flakyRaw) ReadWithTimeout(buf []byte, d time.Duration) (int, error) {
	if f.fail || d == 0 {
		return 0, hid.ErrTimeout
	}
	return f.fakeTransport.ReadWithTimeout(buf, d)
}

func TestCalibrationCaptureDoesNotSwitchSourceOnError(t *testing.T) {
	ctl := &flakyRaw{fakeTransport: fakeTransport{kind: "rawonly"}}
	joy := &fakeTransport{kind: "joystick"}
	h := &HIDDevice{
		link:     &hidLink{dev: ctl, timeout: 10 * time.Millisecond, reportSize: ReportSize},
		joystick: &joystickReader{dev: joy, timeout: 10 * time.Millisecond},
	}
	h.SetCalibrationCapture(true)
	if h.live != liveRaw {
		t.Fatalf("live = %d, want raw", h.live)
	}
	ctl.fail = true
	if _, err := h.ReadOutput(); err == nil {
		t.Fatal("expected the pinned raw read to fail, not fall back")
	}
	if h.live != liveRaw || h.info.LiveSource != "raw" {
		t.Fatalf("source switched mid-capture: live=%d %q", h.live, h.info.LiveSource)
	}
	ctl.fail = false
	o, err := h.ReadOutput()
	if err != nil {
		t.Fatal(err)
	}
	if o.Pedals[0].A != -1234 {
		t.Fatalf("sample = %+v, want raw values", o.Pedals)
	}
}
