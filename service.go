package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"simsonn-pedal-box/internal/pedal"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// PedalService is the Wails-facing API.
type PedalService struct {
	mu               sync.RWMutex
	session          *pedal.Session
	autoSim          bool
	appVersion       string
	simulatorAllowed bool
	debugAllowed     bool
	traceFile        string
}

func NewPedalService(version string, autoSim, simulatorAllowed, debugAllowed bool, traceFile string) *PedalService {
	return &PedalService{
		appVersion:       version,
		autoSim:          autoSim,
		simulatorAllowed: simulatorAllowed,
		debugAllowed:     debugAllowed,
		traceFile:        traceFile,
	}
}

// errDebugDisabled is returned by debug-only calls in release builds.
var errDebugDisabled = errors.New("debug tools are not available in this build")

func (s *PedalService) ServiceStartup(ctx context.Context, options application.ServiceOptions) error {
	log.Printf("service startup (autoSim=%v simulatorAllowed=%v debugAllowed=%v)", s.autoSim, s.simulatorAllowed, s.debugAllowed)
	if s.autoSim {
		_, _ = s.Connect(true, "", "")
	}
	return nil
}

func (s *PedalService) ServiceShutdown() error {
	log.Printf("service shutdown")
	s.mu.Lock()
	sess := s.session
	s.session = nil
	s.mu.Unlock()
	if sess != nil {
		return sess.Close()
	}
	return nil
}

func (s *PedalService) current() *pedal.Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.session
}

func (s *PedalService) require() (*pedal.Session, error) {
	sess := s.current()
	if sess == nil {
		return nil, fmt.Errorf("not connected")
	}
	return sess, nil
}

// Connect opens a device or the simulator. pid accepts a hex string such as
// "0x6011"; an empty value uses the Plus X family.
func (s *PedalService) Connect(sim bool, path string, pid string) (pedal.SessionState, error) {
	log.Printf("connect: sim=%v path=%q pid=%q traceFile=%q", sim, path, pid, s.traceFile)
	if sim && !s.simulatorAllowed {
		return pedal.SessionState{}, fmt.Errorf("simulator is disabled in release builds")
	}
	s.mu.Lock()
	old := s.session
	s.session = nil
	s.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	var pids []uint16
	if strings.TrimSpace(pid) != "" {
		for _, part := range strings.Split(pid, ",") {
			v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(part), "0x"), 16, 16)
			if err != nil {
				return pedal.SessionState{}, fmt.Errorf("bad PID %q", part)
			}
			pids = append(pids, uint16(v))
		}
	}
	sess, err := pedal.OpenSession(pedal.SessionOptions{
		Open: pedal.OpenOptions{
			Sim:     sim,
			Path:    path,
			PIDs:    pids,
			Timeout: pedal.DefaultTimeout,
			Trace:   pedal.NewTrace(),
		},
		BackupDir: pedal.DefaultBackupDir(),
		PollHz:    pedal.DefaultPollRateHz,
		TraceFile: s.traceFile,
	})
	if err != nil {
		log.Printf("connect failed: %v", err)
		return pedal.SessionState{}, err
	}
	sess.StartPolling()
	s.mu.Lock()
	s.session = sess
	s.mu.Unlock()
	st := sess.State()
	log.Printf("connected: pid=0x%04X interface=%d firmware=%d.%d signature=%q simulator=%v backup=%s",
		st.Info.PID, st.Info.Interface, st.Info.Firmware, st.Info.FirmwareSub,
		st.Info.Signature, st.Simulator, st.BackupPath)
	return st, nil
}

func (s *PedalService) Disconnect() error {
	log.Printf("disconnect requested")
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess != nil && sess.State().Busy {
		return fmt.Errorf("a save is in progress; wait for it to finish")
	}
	s.mu.Lock()
	sess = s.session
	s.session = nil
	s.mu.Unlock()
	if sess != nil {
		err := sess.Close()
		if err != nil {
			log.Printf("disconnect failed: %v", err)
		} else {
			log.Printf("disconnected")
		}
		return err
	}
	return nil
}

func (s *PedalService) State() pedal.SessionState {
	sess := s.current()
	if sess == nil {
		return pedal.SessionState{Connected: false}
	}
	return sess.State()
}

func (s *PedalService) Live() pedal.LiveFrame {
	sess := s.current()
	if sess == nil {
		return pedal.LiveFrame{At: time.Now()}
	}
	return sess.Live()
}

func (s *PedalService) StartCalibration() error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	log.Printf("calibration: start")
	err = sess.StartCalibration()
	if err != nil {
		log.Printf("calibration: start failed: %v", err)
	}
	return err
}

func (s *PedalService) CancelCalibration() error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	log.Printf("calibration: cancel")
	sess.CancelCalibration()
	return nil
}

func (s *PedalService) FinishCalibration() ([pedal.PedalCount]pedal.CalibrationResult, error) {
	sess, err := s.require()
	if err != nil {
		return [pedal.PedalCount]pedal.CalibrationResult{}, err
	}
	results, err := sess.FinishCalibration()
	if err != nil {
		log.Printf("calibration: finish failed: %v", err)
		return results, err
	}
	for i, r := range results {
		log.Printf("calibration: pedal=%d moved=%v min=%d center=%d max=%d inverted=%v suspect=%v source=%v",
			i, r.Moved, r.Min, r.Center, r.Max, r.Inverted, r.Suspect, r.Source)
	}
	return results, nil
}

func (s *PedalService) SetSource(pedalIndex int, source string) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	switch strings.ToLower(source) {
	case "angle", "a":
		return sess.SetSource(pedal.Pedal(pedalIndex), pedal.SourceAngle)
	case "pressure", "b":
		return sess.SetSource(pedal.Pedal(pedalIndex), pedal.SourcePressure)
	case "auto":
		return sess.SetSource(pedal.Pedal(pedalIndex), pedal.SourceAuto)
	default:
		return fmt.Errorf("bad source %q", source)
	}
}

func (s *PedalService) Sources() [pedal.PedalCount]pedal.ValueSource {
	sess := s.current()
	if sess == nil {
		return [pedal.PedalCount]pedal.ValueSource{}
	}
	return sess.Sources()
}

func (s *PedalService) AutoSource(pedalIndex int) string {
	sess := s.current()
	if sess == nil || pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return "angle"
	}
	return sess.AutoSource(pedal.Pedal(pedalIndex)).String()
}

func (s *PedalService) ApplyCalibration(results [pedal.PedalCount]pedal.CalibrationResult, bothSlots bool) (int, error) {
	sess, err := s.require()
	if err != nil {
		return 0, err
	}
	applied, err := sess.ApplyCalibration(results, bothSlots)
	if err != nil {
		log.Printf("calibration: apply failed: applied=%d err=%v", applied, err)
	} else {
		log.Printf("calibration: applied=%d", applied)
	}
	return applied, err
}

func (s *PedalService) SetCurve(pedalIndex int, points []float64, bothSlots bool) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.SetCurve(pedal.Pedal(pedalIndex), points, bothSlots)
}

func (s *PedalService) SetInverted(pedalIndex int, inverted, bothSlots bool) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.SetInverted(pedal.Pedal(pedalIndex), inverted, bothSlots)
}

func (s *PedalService) SetDeadbandWindow(pedalIndex, start, end int, bothSlots bool) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.SetDeadbandWindow(pedal.Pedal(pedalIndex), start, end, bothSlots)
}

func (s *PedalService) SetDeadbands(pedalIndex, left, right int, bothSlots bool) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	if left < 0 || left > 255 || right < 0 || right > 255 {
		return fmt.Errorf("deadbands must be 0..255 and left+right < 100")
	}
	if left+right >= 100 {
		return fmt.Errorf("deadbands must satisfy left+right < 100")
	}
	return sess.SetDeadbands(pedal.Pedal(pedalIndex), uint8(left), uint8(right), bothSlots)
}

func (s *PedalService) ApplyLive(pedalIndex int) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.ApplyLive(pedal.Pedal(pedalIndex))
}

func (s *PedalService) SetCalibration(pedalIndex, min, center, max int, bothSlots bool) error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.SetCalibration(pedal.Pedal(pedalIndex), int16(min), int16(center), int16(max), bothSlots)
}

func (s *PedalService) Save() (pedal.SaveResult, error) {
	sess, err := s.require()
	if err != nil {
		return pedal.SaveResult{}, err
	}
	log.Printf("save: start")
	res, err := sess.Save(context.Background())
	logSaveResult("save", res, err)
	return res, err
}

func (s *PedalService) SaveLegacy() (pedal.SaveResult, error) {
	if !s.debugAllowed {
		return pedal.SaveResult{}, errDebugDisabled
	}
	sess, err := s.require()
	if err != nil {
		return pedal.SaveResult{}, err
	}
	log.Printf("save: start (legacy)")
	res, err := sess.SaveLegacy(context.Background())
	logSaveResult("save legacy", res, err)
	return res, err
}

func logSaveResult(op string, res pedal.SaveResult, err error) {
	if err != nil {
		log.Printf("%s: error=%v", op, err)
		return
	}
	log.Printf("%s: verified=%v uncertain=%v legacy=%v crc=%08X readBackCRC=%08X chunks=%d warnings=%v",
		op, res.Verified, res.Uncertain, res.Legacy, res.CRC, res.ReadBackCRC, res.Chunks, res.Warnings)
}

func (s *PedalService) Revert() {
	log.Printf("revert pending changes")
	if sess := s.current(); sess != nil {
		sess.Revert()
	}
}

func (s *PedalService) Reload() error {
	sess, err := s.require()
	if err != nil {
		return err
	}
	log.Printf("reload config from device")
	err = sess.Reload()
	if err != nil {
		log.Printf("reload failed: %v", err)
	}
	return err
}

func (s *PedalService) BackupNow() (string, error) {
	sess, err := s.require()
	if err != nil {
		return "", err
	}
	path, err := sess.BackupNow()
	if err != nil {
		log.Printf("backup failed: %v", err)
	} else {
		log.Printf("backup written: %s", path)
	}
	return path, err
}

func (s *PedalService) Trace(limit int) []pedal.TraceRecord {
	sess := s.current()
	if sess == nil || !s.debugAllowed {
		return nil
	}
	return sess.TraceRecords(limit)
}

func (s *PedalService) ConfigHex() string {
	sess := s.current()
	if sess == nil || !s.debugAllowed {
		return ""
	}
	return pedal.AnnotatedHex(sess.ConfigRaw())
}

func (s *PedalService) ConfigRawHex() string {
	sess := s.current()
	if sess == nil || !s.debugAllowed {
		return ""
	}
	return fmt.Sprintf("%X", sess.ConfigRaw())
}

func (s *PedalService) Interfaces() ([]pedal.InterfaceInfo, error) {
	return pedal.ListInterfaces()
}

func (s *PedalService) ExportDiagnostics() (string, error) {
	if !s.debugAllowed {
		return "", errDebugDisabled
	}
	sess, err := s.require()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(userHome(), "Downloads", "PedalBox")
	if _, err := os.Stat(filepath.Dir(dir)); err != nil {
		dir = filepath.Join(userHome(), "PedalBox")
	}
	path, err := sess.WriteDiagnosticBundle(dir, s.appVersion)
	if err != nil {
		log.Printf("diagnostic export failed: %v", err)
	} else {
		log.Printf("diagnostic export written: %s", path)
	}
	return path, err
}

func (s *PedalService) RawCommand(report int, payloadHex string, timeoutMS int) (string, error) {
	if !s.debugAllowed {
		return "", errDebugDisabled
	}
	sess, err := s.require()
	if err != nil {
		return "", err
	}
	if report < 0 || report > 255 {
		return "", fmt.Errorf("bad report ID")
	}
	b, err := hex.DecodeString(strings.ReplaceAll(payloadHex, " ", ""))
	if err != nil {
		return "", err
	}
	if timeoutMS <= 0 {
		timeoutMS = 750
	}
	log.Printf("raw command: report=%d payload=%X timeoutMs=%d", report, b, timeoutMS)
	r, err := sess.RawCommand(byte(report), b, time.Duration(timeoutMS)*time.Millisecond)
	if err != nil {
		log.Printf("raw command failed: %v", err)
		return "", err
	}
	return strings.ToUpper(fmt.Sprintf("% X", r)), nil
}

func (s *PedalService) SimulatorEnabled() bool { return s.simulatorAllowed }

// DebugEnabled reports whether the Debug panel and its calls are available.
func (s *PedalService) DebugEnabled() bool { return s.debugAllowed }

func (s *PedalService) SimSetPedal(pedalIndex int, value float64) error {
	if !s.simulatorAllowed {
		return fmt.Errorf("simulator is disabled in release builds")
	}
	sess, err := s.require()
	if err != nil {
		return err
	}
	if pedalIndex < 0 || pedalIndex >= pedal.PedalCount {
		return fmt.Errorf("bad pedal index")
	}
	return sess.SetSimPedal(pedal.Pedal(pedalIndex), value)
}

func (s *PedalService) SimSetAuto(on bool) error {
	if !s.simulatorAllowed {
		return fmt.Errorf("simulator is disabled in release builds")
	}
	sess, err := s.require()
	if err != nil {
		return err
	}
	return sess.SetSimAuto(on)
}

func (s *PedalService) SimSetFault(fault string) error {
	if !s.simulatorAllowed {
		return fmt.Errorf("simulator is disabled in release builds")
	}
	sess, err := s.require()
	if err != nil {
		return err
	}
	return sess.SetSimFault(fault)
}

func (s *PedalService) SimFault() string {
	if !s.simulatorAllowed {
		return ""
	}
	sess := s.current()
	if sess == nil {
		return ""
	}
	return sess.SimFault()
}

func (s *PedalService) AppVersion() string { return s.appVersion }

func (s *PedalService) DataDirs() map[string]string {
	return map[string]string{
		"backups": pedal.DefaultBackupDir(),
		"home":    userHome(),
	}
}

func userHome() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// LiveStream is registered with app.HandleStream("live", svc.LiveStream).
func (s *PedalService) LiveStream(c *application.StreamConn) {
	defer c.Close()
	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()
	send := func() {
		sess := s.current()
		var frame pedal.LiveFrame
		if sess == nil {
			frame = pedal.LiveFrame{At: time.Now()}
		} else {
			frame = sess.Live()
		}
		if b, err := json.Marshal(frame); err == nil {
			_ = c.TrySend(b)
		}
	}
	send()
	for {
		select {
		case <-c.Context().Done():
			return
		case <-ticker.C:
			send()
		}
	}
}
