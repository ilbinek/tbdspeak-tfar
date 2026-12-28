package gamevoice

import (
	"math"
	"testing"
)

// The direct-speech level comes from the 25-point volume curve TFAR builds for
// X3DAudio (helpers.cpp:112-143), not from volumeAttenuation directly — the
// scalar call on the on-foot path is commented out (plugin.cpp:554-557). These
// tests pin the curve's three load-bearing properties: it sits on the analytic
// falloff where it samples it, it terminates early, and it never rises.

// tfarVoiceModes are TFAR's TFAR_VOLUME_WHISPERING / _NORMAL / _YELLING
// (addons/core/defines.hpp:55-57).
var tfarVoiceModes = []struct {
	name string
	rng  float64
}{
	{"whisper", 5},
	{"normal", 20},
	{"yelling", 60},
}

// TestCurveSitsOnTheAnalyticFalloffAtItsSamplePoints pins the 19 points upstream
// takes one twentieth of the range apart. Between them X3DAudio interpolates
// linearly, so the curve is a chord approximation — but at the samples themselves
// it must be the real thing, or the whole curve is shifted.
func TestCurveSitsOnTheAnalyticFalloffAtItsSamplePoints(t *testing.T) {
	for _, m := range tfarVoiceModes {
		for k := 1; k <= 19; k++ {
			d := float64(k) * m.rng / 20
			want := volumeAttenuation(d, m.rng)
			if got := curveGain(d, m.rng); math.Abs(got-want) > 1e-9 {
				t.Errorf("%s at %.3fm (sample %d): curve %v, analytic %v",
					m.name, d, k, got, want)
			}
		}
	}
}

// TestCurveEndsAtOneAndAQuarterRanges is where a voice ends.
// The curve's final point is {1.25, 0.0} (helpers.cpp:138), so a speaker is
// silent past 1.25x their range — sooner than volumeAttenuation's own 2x floor,
// and sooner than the `voiceVolume + 15` gate for every stock voice mode.
func TestCurveEndsAtOneAndAQuarterRanges(t *testing.T) {
	for _, m := range tfarVoiceModes {
		cutoff := 1.25 * m.rng
		if g := curveGain(cutoff*0.99, m.rng); g <= 0 {
			t.Errorf("%s just inside %.2fm: gain %v, want audible", m.name, cutoff, g)
		}
		for _, d := range []float64{cutoff, cutoff * 1.01, m.rng * 1.5, m.rng * 2} {
			if g := curveGain(d, m.rng); g != 0 {
				t.Errorf("%s at %.2fm (cutoff %.2fm): gain %v, want silence",
					m.name, d, cutoff, g)
			}
		}
	}
}

// TestCurveNeverRises walks each mode finely. Piecewise-linear interpolation over
// a convex falloff is monotonic by construction, but the four compressed tail
// points (1.05..1.20 carrying distances out to 1.6x the range) are transcribed by
// hand and a transposed pair there would show up as a step back up.
func TestCurveNeverRises(t *testing.T) {
	for _, m := range tfarVoiceModes {
		prev := math.Inf(1)
		for d := 0.0; d <= 1.3*m.rng; d += m.rng / 400 {
			g := curveGain(d, m.rng)
			if g > prev+1e-12 {
				t.Fatalf("%s at %.3fm: gain rose from %v to %v", m.name, d, prev, g)
			}
			prev = g
		}
	}
}

// TestCurveIsFullAtTheSource pins the origin point {0, 1}, and the flat first
// metre that volumeAttenuation's `d <= 1` clamp puts under it.
func TestCurveIsFullAtTheSource(t *testing.T) {
	for _, m := range tfarVoiceModes {
		if g := curveGain(0, m.rng); g != 1 {
			t.Errorf("%s at the source: gain %v, want 1", m.name, g)
		}
	}
	// At whisper range the clamp is wide enough to be audible in its own right:
	// a twentieth of 5 m is 0.25 m, so the first four sample points all land
	// inside 1 m and the curve leaves the source flat. This is why the point table
	// is built per maxDist instead of being precomputed as constants.
	if g := curveGain(0.9, 5); g != 1 {
		t.Errorf("whisper at 0.9m: gain %v, want the unity clamp", g)
	}
}

// TestCurveIsQuieterThanTheAnalyticCurveBeyondTheRange pins the direction of the
// tail compression: past the nominal range upstream's four remaining points carry
// distances out to 1.6x, so the rendered level falls away faster than the
// analytic falloff would. Getting this backwards is what made speech carry too
// far in the first place.
func TestCurveIsQuieterThanTheAnalyticCurveBeyondTheRange(t *testing.T) {
	const rng = 20
	for _, d := range []float64{22, 24, 24.9} {
		curve, analytic := curveGain(d, rng), volumeAttenuation(d, rng)
		if curve >= analytic {
			t.Errorf("at %.1fm: curve %v is not below the analytic %v", d, curve, analytic)
		}
	}
}

// TestCurveGainRejectsAZeroRange guards the degenerate input. A speaker whose
// range resolved to zero has no curve to sit on; silence is the safe reading, and
// the division would otherwise produce a NaN that propagates into the mixer.
func TestCurveGainRejectsAZeroRange(t *testing.T) {
	for _, maxDist := range []float64{0, -1} {
		if g := curveGain(5, maxDist); g != 0 {
			t.Errorf("range %v: gain %v, want 0", maxDist, g)
		}
	}
}
