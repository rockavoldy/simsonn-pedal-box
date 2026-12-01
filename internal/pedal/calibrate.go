package pedal

import (
	"math"
	"sync"
	"time"
)

const (
	// CalibrationSettle is how long samples are ignored after Start. It must
	// exceed the OS input-report queue latency (~130 ms for the joystick on
	// Windows) plus the time the firmware takes to apply the full-range *_pf
	// reset, or the first samples still carry the previous calibration.
	CalibrationSettle  = 300 * time.Millisecond
	CalibrationMinSpan = 200
	// CalibrationFullSpan is the span at which a capture is almost certainly
	// reading a clipped/normalized value instead of real sensor travel. A
	// legitimate full-range capture is a no-op for calibration, so rejecting
	// it is safe and prevents the "old calibration poisons the next one" loop.
	CalibrationFullSpan = 58000
)

type fieldStats struct {
	buf     [3]int16
	n       int
	min     int32
	max     int32
	seen    bool
	rest    int16
	restSet bool
}

func (f *fieldStats) push(v int16) {
	f.buf[f.n%3] = v
	f.n++
	// Only full 3-sample medians are used. Feeding the first one or two raw
	// samples straight into min/max let a single stale or spiky sample set
	// the calibration end point.
	if f.n < 3 {
		return
	}
	med := median3(f.buf, 3)
	// The first filtered sample after the settle window is the resting
	// position: the calibration flow asks the user to release every pedal
	// before pressing, so the value observed before any movement is the
	// "unpressed" end of the range. It is used to detect an inverted sensor
	// (a pedal whose count decreases as it is pressed).
	if !f.restSet {
		f.rest = med
		f.restSet = true
	}
	if !f.seen {
		f.min, f.max = int32(med), int32(med)
		f.seen = true
		return
	}
	if int32(med) < f.min {
		f.min = int32(med)
	}
	if int32(med) > f.max {
		f.max = int32(med)
	}
}

func median3(buf [3]int16, n int) int16 {
	if n <= 0 {
		return 0
	}
	if n == 1 {
		return buf[0]
	}
	if n == 2 {
		return int16((int32(buf[0]) + int32(buf[1])) / 2)
	}
	a, b, c := int32(buf[0]), int32(buf[1]), int32(buf[2])
	if a > b {
		a, b = b, a
	}
	if b > c {
		b, c = c, b
	}
	if a > b {
		a, b = b, a
	}
	return int16(b)
}

// CalibrationResult is the computed calibration for one pedal.
type CalibrationResult struct {
	Pedal        Pedal       `json:"pedal"`
	Source       ValueSource `json:"source"`
	Min          int16       `json:"min"`
	Center       int16       `json:"center"`
	Max          int16       `json:"max"`
	Span         int32       `json:"span"`
	Moved        bool        `json:"moved"`
	Suspect      bool        `json:"suspect,omitempty"`
	Warning      string      `json:"warning,omitempty"`
	Samples      int         `json:"samples"`
	AngleSpan    int32       `json:"angleSpan"`
	PressureSpan int32       `json:"pressureSpan"`
	// Inverted is true when the pedal's resting position is the high end of
	// the captured range (the count decreases as the pedal is pressed). The
	// device needs its per-axis Inverted flag set so the lower count maps to
	// "fully pressed" instead of "released".
	Inverted bool `json:"inverted"`
	// DirectionUnknown is set when the resting position was not clearly at
	// either end of the captured range (for example a pedal already pressed
	// when the capture started). The axis Inverted flag is then left as is.
	DirectionUnknown bool `json:"directionUnknown,omitempty"`
}

// CalibrationRecorder samples both live fields for all pedals.
type CalibrationRecorder struct {
	mu      sync.Mutex
	started time.Time
	settle  time.Duration
	stats   [PedalCount][2]fieldStats
	samples [PedalCount]int
}

func NewCalibrationRecorder(now time.Time) *CalibrationRecorder {
	return &CalibrationRecorder{started: now, settle: CalibrationSettle}
}

func (r *CalibrationRecorder) Reset(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = now
	r.stats = [PedalCount][2]fieldStats{}
	r.samples = [PedalCount]int{}
}

func (r *CalibrationRecorder) Add(o Output, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started.IsZero() || now.Sub(r.started) < r.settle {
		return
	}
	for p := 0; p < PedalCount; p++ {
		r.stats[p][0].push(o.Pedals[p].A)
		r.stats[p][1].push(o.Pedals[p].B)
		r.samples[p]++
	}
}

func (r *CalibrationRecorder) Samples(p Pedal) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !p.Valid() {
		return 0
	}
	return r.samples[p]
}

// Result computes the calibration for one pedal / one field.
func (r *CalibrationRecorder) Result(p Pedal, source ValueSource) CalibrationResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resultLocked(p, source)
}

func (r *CalibrationRecorder) resultLocked(p Pedal, source ValueSource) CalibrationResult {
	res := CalibrationResult{Pedal: p, Source: source}
	if !p.Valid() {
		return res
	}
	a := &r.stats[p][0]
	b := &r.stats[p][1]
	if a.seen {
		res.AngleSpan = a.max - a.min
	}
	if b.seen {
		res.PressureSpan = b.max - b.min
	}
	f := a
	if source == SourcePressure {
		f = b
	}
	if !f.seen {
		return res
	}
	lo := int16(f.min)
	hi := int16(f.max)
	if lo > hi {
		lo, hi = hi, lo
	}
	res.Min, res.Center, res.Max = lo, calibrationCenter(lo, hi), hi
	res.Span = int32(hi) - int32(lo)
	res.Samples = r.samples[p]
	res.Moved = res.Span >= CalibrationMinSpan
	// A sensor is inverted when the resting position sits in the upper half of
	// the captured range. Only trust the detection once there is enough span to
	// distinguish rest from the midpoint of the noise.
	// A mid-travel rest is ambiguous, so it must not flip the flag: the rest
	// has to sit in the outer quarter of the range at one end.
	if f.restSet && res.Span >= CalibrationMinSpan {
		quarter := (f.max - f.min) / 4
		switch rest := int32(f.rest); {
		case rest <= f.min+quarter:
			res.Inverted = false
		case rest >= f.max-quarter:
			res.Inverted = true
		default:
			res.DirectionUnknown = true
			res.Warning = "the pedal was not at rest when the capture started; travel direction (invert) left unchanged. Release all pedals before Start and re-run to detect it."
		}
	}
	if res.Span >= CalibrationFullSpan {
		// A capture this wide means the live value was pinned at both int16
		// limits. That happens when the sampled path is still shaped by the
		// old (too narrow) calibration, not when the pedal physically moved.
		// Treat it as a failed capture instead of writing a range that makes
		// the pedal reach full output after only a fraction of its travel.
		res.Suspect = true
		res.Warning = "captured span is almost the full int16 range; the live source was probably clipped by the previous calibration. Re-run the capture."
	}
	return res
}

// AutoSource chooses the field with the larger observed span.
func (r *CalibrationRecorder) AutoSource(p Pedal) ValueSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !p.Valid() {
		return SourceAngle
	}
	a := r.stats[p][0]
	b := r.stats[p][1]
	if b.seen && (!a.seen || b.max-b.min > a.max-a.min) {
		return SourcePressure
	}
	return SourceAngle
}

// Results returns one result per pedal; sources are the requested fields. If a
// source is negative, auto-detection is used.
func (r *CalibrationRecorder) Results(sources [PedalCount]int) [PedalCount]CalibrationResult {
	var out [PedalCount]CalibrationResult
	for p := 0; p < PedalCount; p++ {
		src := ValueSource(sources[p])
		if sources[p] < 0 || src == SourceAuto {
			src = r.AutoSource(Pedal(p))
		}
		out[p] = r.Result(Pedal(p), src)
	}
	return out
}

func (r *CalibrationRecorder) Started() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
}

func (r *CalibrationRecorder) Elapsed(now time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started.IsZero() {
		return 0
	}
	return now.Sub(r.started)
}

func clampToInt16(v int32) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(v)
}

// calibrationCenter matches the stock app for negative load-cell ranges:
// it floors the midpoint instead of truncating toward zero.
func calibrationCenter(lo, hi int16) int16 {
	sum := int32(lo) + int32(hi)
	center := sum / 2
	if sum < 0 && sum%2 != 0 {
		center--
	}
	return clampToInt16(center)
}
