package pedal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SessionOptions configures a connected pedal session.
type SessionOptions struct {
	Open      OpenOptions
	BackupDir string
	PollHz    int
	TraceFile string
}

// SessionState is a JSON-friendly snapshot for the UI.
type SessionState struct {
	Connected         bool                    `json:"connected"`
	Simulator         bool                    `json:"simulator"`
	Info              DeviceInfo              `json:"info"`
	Config            ConfigSummary           `json:"config"`
	BaseCRC           uint32                  `json:"baseCrc"`
	Dirty             bool                    `json:"dirty"`
	Diff              []ByteDiff              `json:"diff,omitempty"`
	Last              Output                  `json:"last"`
	LastAt            time.Time               `json:"lastAt"`
	Calibrating       bool                    `json:"calibrating"`
	CalibrationSample [PedalCount]int         `json:"calibrationSamples"`
	Sources           [PedalCount]ValueSource `json:"sources"`
	Save              *SaveResult             `json:"save,omitempty"`
	LastError         string                  `json:"lastError,omitempty"`
	BackupPath        string                  `json:"backupPath,omitempty"`
	TraceCount        int                     `json:"traceCount"`
	Busy              bool                    `json:"busy"`
}

// Session owns a device and the base/working configuration.
type Session struct {
	mu              sync.RWMutex
	dev             Device
	trace           *Trace
	info            DeviceInfo
	base            *Config
	working         *Config
	recorder        *CalibrationRecorder
	calib           bool
	calibSource     string
	sources         [PedalCount]ValueSource
	last            Output
	lastAt          time.Time
	save            *SaveResult
	lastErr         string
	cfg1Unsupported bool
	backup          string
	backupDir       string
	pollHz          int
	pollStop        context.CancelFunc
	pollWG          sync.WaitGroup
	busy            atomic.Bool
	polling         atomic.Bool
}

var unsafeFilename = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// DefaultBackupDir returns a per-user directory for config backups.
func DefaultBackupDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "PedalBox", "backups")
}

// OpenSession opens the device, reads the config, and writes an initial backup.
func OpenSession(opts SessionOptions) (*Session, error) {
	if opts.PollHz <= 0 {
		opts.PollHz = DefaultPollRateHz
	}
	if opts.BackupDir == "" {
		opts.BackupDir = DefaultBackupDir()
	}
	trace := opts.Open.Trace
	if trace == nil {
		trace = NewTrace()
	}
	if opts.TraceFile != "" {
		if err := trace.SetFile(opts.TraceFile); err != nil {
			return nil, fmt.Errorf("trace file: %w", err)
		}
	}
	dev, err := Open(opts.Open)
	if err != nil {
		_ = trace.Close()
		return nil, err
	}
	s := &Session{
		dev:       dev,
		trace:     trace,
		info:      dev.Info(),
		backupDir: opts.BackupDir,
		pollHz:    opts.PollHz,
		sources:   [PedalCount]ValueSource{SourcePressure, SourcePressure, SourcePressure},
	}
	if sig, err := dev.ReadSig(); err == nil && sig != "" {
		s.info.Signature = sig
		// Firmware SG1010 (Plus X 2.1.10) ignores CFG1 op1. Skip the probe
		// so the first save does not spend 1.5 s timing out before the
		// legacy report-4 fallback.
		if strings.Contains(sig, "SG1010") {
			s.cfg1Unsupported = true
		}
	}
	raw, err := dev.ReadConfig()
	if err != nil {
		_ = dev.Close()
		_ = trace.Close()
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := NewConfig(raw)
	if err != nil {
		_ = dev.Close()
		_ = trace.Close()
		return nil, err
	}
	pids := opts.Open.PIDs
	if len(pids) == 0 && !opts.Open.AllowAnyPID {
		pids = PlusXFamilyPIDs
	}
	if err := cfg.Validate(pids); err != nil {
		_ = dev.Close()
		_ = trace.Close()
		return nil, err
	}
	s.base = cfg
	s.working = cfg.Clone()
	s.info.Firmware = cfg.U16(offFirmwareVersion)
	s.info.FirmwareSub = cfg.U16(offFirmwareSub)
	s.info.DeviceName = cfg.Summary().DeviceName
	s.info.Simulator = opts.Open.Sim
	path, err := s.writeBackup(cfg)
	if err != nil {
		_ = dev.Close()
		_ = trace.Close()
		return nil, fmt.Errorf("initial backup failed (writes disabled): %w", err)
	}
	s.backup = path
	return s, nil
}

func (s *Session) Trace() *Trace  { return s.trace }
func (s *Session) Device() Device { return s.dev }

func (s *Session) Close() error {
	s.StopPolling()
	var err error
	if s.dev != nil {
		err = s.dev.Close()
	}
	if s.trace != nil {
		_ = s.trace.Close()
	}
	return err
}

// StartPolling begins sampling read_output. Only one poller runs at a time.
func (s *Session) StartPolling() {
	s.mu.Lock()
	oldCancel := s.pollStop
	s.pollStop = nil
	hz := s.pollHz
	s.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
		s.pollWG.Wait()
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.pollStop = cancel
	s.mu.Unlock()

	interval := time.Second / time.Duration(hz)
	if interval < 5*time.Millisecond {
		interval = 5 * time.Millisecond
	}
	s.polling.Store(true)
	s.pollWG.Add(1)
	go func() {
		defer s.pollWG.Done()
		defer s.polling.Store(false)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.busy.Load() {
					continue
				}
				o, err := s.dev.ReadOutput()
				now := time.Now()
				info := s.dev.Info()
				s.mu.Lock()
				if info.LiveSource != "" {
					s.info.LiveSource = info.LiveSource
				}
				if err != nil {
					if s.lastErr == "" {
						s.lastErr = err.Error()
					}
				} else {
					s.last = o
					s.lastAt = now
					s.lastErr = ""
					// Only record samples from the source the capture started
					// on; raw counts and normalized joystick values must
					// never share one min/max.
					if s.calib && s.recorder != nil && (s.calibSource == "" || info.LiveSource == s.calibSource) {
						s.recorder.Add(o, now)
					}
				}
				s.mu.Unlock()
			}
		}
	}()
}

func (s *Session) StopPolling() {
	s.mu.Lock()
	cancel := s.pollStop
	s.pollStop = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		s.pollWG.Wait()
	}
}

func (s *Session) State() SessionState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	diffs := Diff(s.base, s.working)
	st := SessionState{
		Connected:   s.dev != nil,
		Simulator:   s.info.Simulator,
		Info:        s.info,
		Config:      s.working.Summary(),
		BaseCRC:     s.base.CRC32(),
		Dirty:       len(diffs) > 0,
		Diff:        diffs,
		Last:        s.last,
		LastAt:      s.lastAt,
		Calibrating: s.calib,
		Sources:     s.sources,
		Save:        s.save,
		LastError:   s.lastErr,
		BackupPath:  s.backup,
		TraceCount:  s.trace.Len(),
		Busy:        s.busy.Load(),
	}
	if s.recorder != nil {
		for p := 0; p < PedalCount; p++ {
			st.CalibrationSample[p] = s.recorder.Samples(Pedal(p))
		}
	}
	return st
}

func (s *Session) LastOutput() (Output, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.last, s.lastAt
}

func (s *Session) ConfigRaw() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.working.Bytes()
}

func (s *Session) BaseRaw() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.base.Bytes()
}

func (s *Session) TraceRecords(limit int) []TraceRecord {
	return s.trace.Snapshot(limit)
}

func (s *Session) SetCurve(p Pedal, points []float64, bothSlots bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	if err := s.working.SetCurve(p, points, bothSlots); err != nil {
		return err
	}
	s.clearSaveLocked()
	return nil
}

// SetInverted sets or clears a pedal's Inverted axis flag in the working
// config. The flag persists via Save (it is not carried by the *_pf payload,
// so the device applies it after a reconnect).
func (s *Session) SetInverted(p Pedal, inverted, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("invert: invalid pedal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	if err := s.working.SetInverted(p, inverted, bothSlots); err != nil {
		return err
	}
	s.clearSaveLocked()
	return nil
}

// SetDeadbandWindow expresses the deadzone as raw start/end percentages:
// raw 0..start is dead, start maps to 0% response, end maps to 100%, and
// raw end..100 is clamped. The device stores start in leftDeadband and
// (100-end) in rightDeadband.
func (s *Session) SetDeadbandWindow(p Pedal, start, end int, bothSlots bool) error {
	if !p.Valid() {
		return fmt.Errorf("deadband: invalid pedal")
	}
	if start < 0 || end > 100 || start >= end {
		return fmt.Errorf("deadband: need 0 <= start < end <= 100")
	}
	return s.SetDeadbands(p, uint8(start), uint8(100-end), bothSlots)
}

func (s *Session) SetDeadbands(p Pedal, left, right uint8, bothSlots bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	if err := s.working.SetDeadbands(p, left, right, bothSlots); err != nil {
		return err
	}
	s.clearSaveLocked()
	return nil
}

func (s *Session) SetCalibration(p Pedal, min, center, max int16, bothSlots bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	if err := s.working.SetCalibration(p, min, center, max, bothSlots); err != nil {
		return err
	}
	s.clearSaveLocked()
	return nil
}

// ApplyLive sends the current per-pedal parameters without touching flash.
// This is the "apply now" path used by the curve/deadzone editors.
func (s *Session) ApplyLive(p Pedal) error {
	if !p.Valid() {
		return fmt.Errorf("invalid pedal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	_, err := s.dev.SendPF(p, s.working.PF(p))
	return err
}

func (s *Session) clearSaveLocked() { s.save = nil }

func (s *Session) Revert() {
	s.mu.Lock()
	if s.busy.Load() {
		s.mu.Unlock()
		return
	}
	changed := ChangedPedals(Diff(s.base, s.working))
	base := s.base.Clone()
	s.working = base.Clone()
	s.save = nil
	s.mu.Unlock()

	// Live *_pf state may already have been applied; put the base parameters
	// back on the device on a best-effort basis. Flash is untouched.
	for p := 0; p < PedalCount; p++ {
		if changed[Pedal(p)] {
			_, _ = s.dev.SendPF(Pedal(p), base.PF(Pedal(p)))
		}
	}
}

// LoadPending replaces the working config, provided the diff only touches
// fields this application is allowed to write.
func (s *Session) LoadPending(raw []byte) error {
	cfg, err := NewConfig(raw)
	if err != nil {
		return err
	}
	if err := cfg.Validate(nil); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	if err := ValidateDiff(Diff(s.base, cfg)); err != nil {
		return err
	}
	s.working = cfg
	s.save = nil
	return nil
}

// Reload discards pending changes and reads the config from the device again.
func (s *Session) Reload() error {
	s.mu.Lock()
	if s.busy.Load() {
		s.mu.Unlock()
		return fmt.Errorf("pedal: busy saving")
	}
	s.mu.Unlock()
	raw, err := s.dev.ReadConfig()
	if err != nil {
		return err
	}
	cfg, err := NewConfig(raw)
	if err != nil {
		return err
	}
	if err := cfg.Validate(nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.base = cfg
	s.working = cfg.Clone()
	s.save = nil
	s.lastErr = ""
	s.mu.Unlock()
	return nil
}

func (s *Session) StartCalibration() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return fmt.Errorf("pedal: busy saving")
	}
	s.recorder = NewCalibrationRecorder(time.Now())
	s.calib = true
	s.lastErr = ""
	// Capture untempered travel: use only the vendor read_output fields (the
	// MI_00 joystick reports normalized values), remove the response window
	// and curve live, and reset the axis to full range before sampling.
	s.dev.SetCalibrationCapture(true)
	for p := 0; p < PedalCount; p++ {
		// The live joystick can follow either the raw (0/1/2) or output
		// (3/4/5) slot depending on firmware, so reset BOTH to full range.
		// Otherwise a previous (narrow) calibration keeps clamping the raw
		// reading and the pedal cannot move beyond the already-saved min/max.
		_, _ = s.dev.SendPF(Pedal(p), s.working.RawPFForAxis(Pedal(p).RawAxis()))
		_, _ = s.dev.SendPF(Pedal(p), s.working.RawPF(Pedal(p)))
	}
	s.calibSource = s.dev.Info().LiveSource
	s.info.LiveSource = s.calibSource
	s.recorder.Reset(time.Now())
	return nil
}

func (s *Session) restoreLiveLocked() {
	for p := 0; p < PedalCount; p++ {
		// Restore both slots in case the capture reset touched the raw slot
		// too; the output slot is sent last so it wins if the firmware applies
		// a single *_pf payload to both slots.
		_, _ = s.dev.SendPF(Pedal(p), s.working.PFForAxis(Pedal(p).RawAxis()))
		_, _ = s.dev.SendPF(Pedal(p), s.working.PF(Pedal(p)))
	}
}

func (s *Session) CancelCalibration() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calib = false
	s.recorder = nil
	s.calibSource = ""
	s.dev.SetCalibrationCapture(false)
	s.restoreLiveLocked()
}

func (s *Session) CalibrationRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.calib
}

func (s *Session) AutoSource(p Pedal) ValueSource {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.recorder == nil {
		return SourceAngle
	}
	return s.recorder.AutoSource(p)
}

func (s *Session) FinishCalibration() ([PedalCount]CalibrationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calib = false
	if s.recorder == nil {
		return [PedalCount]CalibrationResult{}, fmt.Errorf("calibration: not started")
	}
	sources := [PedalCount]int{-1, -1, -1}
	for p := 0; p < PedalCount; p++ {
		switch s.sources[p] {
		case SourcePressure:
			sources[p] = int(SourcePressure)
		case SourceAuto:
			sources[p] = -1
		default:
			sources[p] = int(SourceAngle)
		}
	}
	results := s.recorder.Results(sources)
	if s.calibSource != "joystick" {
		// A wide raw/vendor capture can be legitimate: those sources are
		// pre-calibration sensor counts. The clipped-range warning only makes
		// sense for the normalized joystick output. Other warnings (such as an
		// ambiguous rest position) still apply.
		for p := range results {
			if results[p].Suspect {
				results[p].Suspect = false
				results[p].Warning = ""
			}
		}
	}
	s.calibSource = ""
	for p := 0; p < PedalCount; p++ {
		if s.sources[p] == SourceAuto {
			s.sources[p] = results[p].Source
		}
	}
	s.recorder = nil
	// Sampling is complete; put the user's curve/window back on the device.
	s.dev.SetCalibrationCapture(false)
	s.restoreLiveLocked()
	return results, nil
}

func (s *Session) SetSource(p Pedal, source ValueSource) error {
	if !p.Valid() {
		return fmt.Errorf("calibration: invalid pedal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources[p] = source
	return nil
}

func (s *Session) Sources() [PedalCount]ValueSource {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sources
}

func (s *Session) ApplyCalibration(results [PedalCount]CalibrationResult, bothSlots bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy.Load() {
		return 0, fmt.Errorf("pedal: busy saving")
	}
	// Calibration always writes the paired raw + output slots (0/1/2 and
	// 3/4/5), matching the stock app. On firmware where the live joystick is
	// derived from the raw slot, writing only the output slot leaves the
	// pedal unchanged even though the config looks calibrated. The caller's
	// flag is kept for API compatibility; curve/window edits still own their
	// own both-slots option.
	bothSlots = true
	applied := 0
	suspect := 0
	for p := 0; p < PedalCount; p++ {
		r := results[p]
		if !r.Moved {
			continue
		}
		if r.Suspect {
			suspect++
			continue
		}
		if err := s.working.SetCalibration(Pedal(p), r.Min, r.Center, r.Max, bothSlots); err != nil {
			return applied, err
		}
		// Preserve the travel direction: an inverted sensor keeps the lower
		// count as "pressed" via the axis Inverted flag. When the capture
		// could not tell the direction, keep whatever the config has.
		if !r.DirectionUnknown {
			if err := s.working.SetInverted(Pedal(p), r.Inverted, bothSlots); err != nil {
				return applied, err
			}
		}
		// Put the new calibration on the device immediately. Waiting for Save
		// leaves the old range live, so the UI shows the previous (possibly
		// clipped) response until the flash write finishes. Both slots are
		// written because the live joystick can follow either one.
		_, _ = s.dev.SendPF(Pedal(p), s.working.PFForAxis(Pedal(p).RawAxis()))
		_, _ = s.dev.SendPF(Pedal(p), s.working.PF(Pedal(p)))
		applied++
	}
	s.save = nil
	if applied == 0 {
		s.restoreLiveLocked()
		if suspect > 0 {
			return 0, ErrCalibrationClip
		}
		return 0, ErrNoMovement
	}
	// Some pedals may have produced a clipped capture. They are not applied;
	// surface that without discarding the good ones.
	if suspect > 0 {
		s.lastErr = fmt.Sprintf("calibration: %d pedal(s) had a clipped capture and were not applied", suspect)
	}
	return applied, nil
}

// Save applies pending changes live and persists the config.
func (s *Session) Save(ctx context.Context) (SaveResult, error) {
	s.mu.Lock()
	if s.busy.Load() {
		s.mu.Unlock()
		return SaveResult{}, fmt.Errorf("pedal: save already in progress")
	}
	diffs := Diff(s.base, s.working)
	if len(diffs) == 0 {
		s.mu.Unlock()
		return SaveResult{Verified: true, CRC: s.base.CRC32(), At: time.Now()}, nil
	}
	if err := ValidateDiff(diffs); err != nil {
		s.mu.Unlock()
		return SaveResult{}, err
	}
	s.busy.Store(true)
	working := s.working.Clone()
	base := s.base
	skipCFG1 := s.cfg1Unsupported
	s.mu.Unlock()

	defer s.busy.Store(false)
	select {
	case <-ctx.Done():
		return SaveResult{}, ctx.Err()
	default:
	}

	res := SaveResult{CRC: working.CRC32(), At: time.Now()}
	changed := ChangedPedals(diffs)
	for p := 0; p < PedalCount; p++ {
		if !changed[Pedal(p)] {
			continue
		}
		if _, err := s.dev.SendPF(Pedal(p), working.PF(Pedal(p))); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %v", Pedal(p).PFCommand(), err))
		}
	}

	// Keep the pre-save blob as an extra rollback point.
	if _, err := s.writeBackup(base); err != nil {
		res.Warnings = append(res.Warnings, "pre-save backup: "+err.Error())
	}

	var saved SaveResult
	var err error
	if skipCFG1 {
		res.Legacy = true
		res.Warnings = append(res.Warnings, "using legacy report-4 writer")
		saved, err = s.dev.SaveConfigLegacy(working.Bytes())
	} else {
		saved, err = s.dev.SaveConfig(working.Bytes())
	}
	if err != nil && errors.Is(err, ErrCFG1Unsupported) {
		// Firmware 2.1.10 rejects CFG1 at op1. The stock app falls back to
		// the legacy report-4 writer for these units.
		res.Warnings = append(res.Warnings, "CFG1 not supported; retrying with the legacy report-4 writer")
		legacy, lerr := s.dev.SaveConfigLegacy(working.Bytes())
		if lerr == nil {
			saved = legacy
			err = nil
			res.Legacy = true
			s.mu.Lock()
			s.cfg1Unsupported = true
			s.mu.Unlock()
		} else {
			saved = legacy
			err = fmt.Errorf("CFG1 unsupported and legacy save failed: %w", lerr)
		}
	}
	res.Legacy = saved.Legacy
	if saved.Chunks > 0 && res.Chunks == 0 {
		res.Chunks = saved.Chunks
	}
	if saved.ReadBackCRC != 0 {
		res.ReadBackCRC = saved.ReadBackCRC
	}
	if saved.Warnings != nil {
		res.Warnings = append(res.Warnings, saved.Warnings...)
	}
	if err != nil {
		res.Uncertain = saved.Uncertain
		res.Error = err.Error()
		s.mu.Lock()
		s.save = &res
		s.lastErr = err.Error()
		s.mu.Unlock()
		return res, err
	}
	res.Verified = saved.Verified
	res.Uncertain = saved.Uncertain
	s.mu.Lock()
	s.base = working
	s.working = working.Clone()
	s.save = &res
	s.lastErr = ""
	s.mu.Unlock()
	return res, nil
}

// SaveLegacy is an explicit fallback for firmware without CFG1 support.
func (s *Session) SaveLegacy(ctx context.Context) (SaveResult, error) {
	s.mu.Lock()
	if s.busy.Load() {
		s.mu.Unlock()
		return SaveResult{}, fmt.Errorf("pedal: save already in progress")
	}
	diffs := Diff(s.base, s.working)
	if len(diffs) == 0 {
		s.mu.Unlock()
		return SaveResult{Verified: true, CRC: s.base.CRC32(), At: time.Now()}, nil
	}
	if err := ValidateDiff(diffs); err != nil {
		s.mu.Unlock()
		return SaveResult{}, err
	}
	s.busy.Store(true)
	working := s.working.Clone()
	base := s.base
	s.mu.Unlock()
	defer s.busy.Store(false)
	select {
	case <-ctx.Done():
		return SaveResult{}, ctx.Err()
	default:
	}
	res := SaveResult{CRC: working.CRC32(), At: time.Now(), Legacy: true}
	changed := ChangedPedals(diffs)
	for p := 0; p < PedalCount; p++ {
		if changed[Pedal(p)] {
			if _, err := s.dev.SendPF(Pedal(p), working.PF(Pedal(p))); err != nil {
				res.Warnings = append(res.Warnings, err.Error())
			}
		}
	}
	if _, err := s.writeBackup(base); err != nil {
		res.Warnings = append(res.Warnings, "pre-save backup: "+err.Error())
	}
	saved, err := s.dev.SaveConfigLegacy(working.Bytes())
	res.Chunks = saved.Chunks
	res.ReadBackCRC = saved.ReadBackCRC
	res.Uncertain = saved.Uncertain
	if err != nil {
		res.Error = err.Error()
		s.mu.Lock()
		s.save = &res
		s.lastErr = err.Error()
		s.mu.Unlock()
		return res, err
	}
	res.Verified = saved.Verified
	s.mu.Lock()
	s.base = working
	s.working = working.Clone()
	s.save = &res
	s.lastErr = ""
	s.cfg1Unsupported = true
	s.mu.Unlock()
	return res, nil
}

func (s *Session) BackupNow() (string, error) {
	s.mu.RLock()
	cfg := s.working.Clone()
	s.mu.RUnlock()
	return s.writeBackup(cfg)
}

func (s *Session) writeBackup(cfg *Config) (string, error) {
	if err := os.MkdirAll(s.backupDir, 0o755); err != nil {
		return "", err
	}
	serial := unsafeFilename.ReplaceAllString(s.info.Serial, "_")
	if serial == "" {
		serial = "device"
	}
	stem := fmt.Sprintf("%s-%04X-%s", time.Now().Format("20060102-150405.000"), s.info.PID, serial)
	binPath := filepath.Join(s.backupDir, stem+".bin")
	if err := os.WriteFile(binPath, cfg.Bytes(), 0o644); err != nil {
		return "", err
	}
	jsonPath := filepath.Join(s.backupDir, stem+".json")
	if data, err := marshalJSON(cfg.Summary()); err == nil {
		_ = os.WriteFile(jsonPath, data, 0o644)
	}
	return binPath, nil
}

func (s *Session) RawCommand(reportID byte, payload []byte, timeout time.Duration) ([]byte, error) {
	switch d := s.dev.(type) {
	case *HIDDevice:
		return d.link.raw(reportID, payload, timeout)
	case *SimDevice:
		frame := make([]byte, ReportSize)
		frame[0] = reportID
		copy(frame[1:], payload)
		s.trace.Add("tx", frame, "raw", nil, "sim")
		r := make([]byte, 8)
		r[0] = reportID
		copy(r[1:], "SIM-ACK")
		s.trace.Add("rx", r, "raw", nil, "sim")
		return r, nil
	default:
		return nil, fmt.Errorf("raw command not supported")
	}
}

func (s *Session) SetSimPedal(p Pedal, value float64) error {
	sim, ok := s.dev.(*SimDevice)
	if !ok {
		return fmt.Errorf("not in simulator mode")
	}
	return sim.SetPedal(p, value)
}

func (s *Session) SetSimAuto(on bool) error {
	sim, ok := s.dev.(*SimDevice)
	if !ok {
		return fmt.Errorf("not in simulator mode")
	}
	sim.SetAuto(on)
	return nil
}

func (s *Session) SetSimFault(fault string) error {
	sim, ok := s.dev.(*SimDevice)
	if !ok {
		return fmt.Errorf("not in simulator mode")
	}
	sim.SetFault(fault)
	return nil
}

func (s *Session) SimFault() string {
	sim, ok := s.dev.(*SimDevice)
	if !ok {
		return ""
	}
	return sim.Fault()
}
