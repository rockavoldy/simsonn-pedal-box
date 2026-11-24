package pedal

import (
	"fmt"
	"math"
)

const CurvePoints = 11

// IdentityCurve is the stock Plus X preset (0..100% in 10% steps).
var IdentityCurve = [CurvePoints]float64{0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// EncodeCurve converts 0..100 percent points to the device's int8 storage.
// stored = round(2*pct - 100), i.e. 0% -> -100, 50% -> 0, 100% -> +100.
func EncodeCurve(points []float64) ([CurvePoints]int8, error) {
	var out [CurvePoints]int8
	if len(points) != CurvePoints {
		return out, fmt.Errorf("curve: need %d points, got %d", CurvePoints, len(points))
	}
	for i, p := range points {
		if math.IsNaN(p) || math.IsInf(p, 0) {
			return out, fmt.Errorf("curve: point %d is not a number", i)
		}
		p = clampFloat(p, 0, 100)
		v := int(math.Round(2*p - 100))
		if v < -100 {
			v = -100
		}
		if v > 100 {
			v = 100
		}
		out[i] = int8(v)
	}
	return out, nil
}

// DecodeCurve converts stored int8 values back to 0..100 percent.
func DecodeCurve(c [CurvePoints]int8) [CurvePoints]float64 {
	var out [CurvePoints]float64
	for i, v := range c {
		out[i] = (float64(v) + 100) / 2
	}
	return out
}

// CurveAt linearly interpolates the 11-point curve at x (0..100).
func CurveAt(c [CurvePoints]int8, x float64) float64 {
	p := DecodeCurve(c)
	return CurveAtPercent(p, x)
}

// CurveAtPercent linearly interpolates 0..100 percent points at x.
func CurveAtPercent(points [CurvePoints]float64, x float64) float64 {
	x = clampFloat(x, 0, 100)
	pos := x / 10
	i := int(math.Floor(pos))
	if i >= CurvePoints-1 {
		return clampFloat(points[CurvePoints-1], 0, 100)
	}
	frac := pos - float64(i)
	v := points[i] + (points[i+1]-points[i])*frac
	return clampFloat(v, 0, 100)
}

// IsMonotonic reports whether the curve never decreases.
func IsMonotonic(points []float64) bool {
	for i := 1; i < len(points); i++ {
		if points[i]+1e-9 < points[i-1] {
			return false
		}
	}
	return true
}
