package pedal

import "time"

// LivePedal is the computed view of one live pedal record.
type LivePedal struct {
	A          int16   `json:"a"`
	B          int16   `json:"b"`
	Flag       uint8   `json:"flag"`
	Source     string  `json:"source"`
	RawPercent float64 `json:"rawPercent"`
	OutPercent float64 `json:"outPercent"`
}

// LiveFrame is streamed to the UI at a modest rate.
type LiveFrame struct {
	At        time.Time    `json:"at"`
	Seq       uint8        `json:"seq"`
	Connected bool         `json:"connected"`
	Simulator bool         `json:"simulator"`
	Pedals    [3]LivePedal `json:"pedals"`
}

// Live computes the current percentage view from the last read_output sample.
func (s *Session) Live() LiveFrame {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f := LiveFrame{
		At:        s.lastAt,
		Seq:       s.last.Seq,
		Connected: s.dev != nil,
		Simulator: s.info.Simulator,
	}
	// The MI_00 joystick is the device's final output. It is already scaled
	// to the full int16 range and already has the axis calibration, response
	// window and curve applied. Mapping it through the stored calibration a
	// second time makes a small raw range (for example 5k..10k counts) look
	// like it covers the whole travel before the pedal is even half pressed.
	// Vendor read_output and read_raw values, on the other hand, are the
	// pre-calibration sensor counts and must be mapped by the app.
	normalized := s.info.LiveSource == "joystick"
	for p := 0; p < PedalCount; p++ {
		sm := s.last.Pedals[p]
		src := s.sources[p]
		axis := p + 3
		v := sm.Value(src)
		if normalized {
			pct := int16Percent(v)
			// The joystick is the device's own output; if the axis is flagged
			// inverted (and the firmware does not already flip the joystick for
			// this flag), reflect the direction in the app's readout too.
			if s.working.AxisInverted(axis) {
				pct = 100 - pct
			}
			f.Pedals[p] = LivePedal{
				A:          sm.A,
				B:          sm.B,
				Flag:       sm.Flag,
				Source:     src.String(),
				RawPercent: pct,
				OutPercent: pct,
			}
			continue
		}
		// The stock config calibrates the output axes (3/4/5); the raw axes
		// often keep the 0x7FFF "unused" sentinel. RawPercent is measured
		// against the un-deadbanded base so the window is visible in the UI.
		lo, hi := s.working.AxisResponseBase(axis)
		pct := 0.0
		// A full -32767..32767 calibration is valid; only a degenerate
		// range (unused sentinel 32767/32767/32767) has no useful span.
		if hi > lo {
			pct = (float64(v) - float64(lo)) / (float64(hi) - float64(lo)) * 100
		}
		// An inverted axis stores rest at the high end of the range, so the
		// raw percentage must be flipped to read 0% at rest and 100% pressed.
		if s.working.AxisInverted(axis) {
			pct = 100 - pct
		}
		pct = clampFloat(pct, 0, 100)
		left, right := s.working.AxisDeadbands(axis)
		windowPct := applyDeadband(pct, left, right)
		f.Pedals[p] = LivePedal{
			A:          sm.A,
			B:          sm.B,
			Flag:       sm.Flag,
			Source:     src.String(),
			RawPercent: pct,
			OutPercent: CurveAt(s.working.AxisCurve(axis), windowPct),
		}
	}
	return f
}

// int16Percent maps a normalized device value (-32767..32767) to 0..100.
func int16Percent(v int16) float64 {
	return clampFloat((float64(v)+32767)/65534*100, 0, 100)
}

// applyDeadband maps a raw 0..100 percentage through the response window.
// left is the start percentage; right is the size of the dead zone at the top,
// so the end is 100-right.
func applyDeadband(pct float64, left, right uint8) float64 {
	start := float64(left)
	end := 100 - float64(right)
	if end <= start {
		return 0
	}
	return clampFloat((pct-start)/(end-start)*100, 0, 100)
}
