package gamevoice

import (
	"math"
	"testing"
)

// A transmit range and a speak distance arrive from another player's client,
// relayed by the server, and positions arrive from the local extension link.
// A NaN range that got through the range guards in Hear would reach
// calcErrorLevel as a NaN ratio and panic every listener in the channel. These pin the guards as total.

func TestCalcErrorLevelIsTotal(t *testing.T) {
	for _, r := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1, 1e300} {
		got := calcErrorLevel(r) // must not panic
		if !(got >= 0 && got <= 1) {
			t.Errorf("calcErrorLevel(%v) = %v, want a level in [0,1]", r, got)
		}
	}
	// No usable ratio reads as the table's first entry, the way a negative
	// ratio always has.
	if got := calcErrorLevel(math.NaN()); got != errorLevels[0] {
		t.Errorf("calcErrorLevel(NaN) = %v, want %v", got, errorLevels[0])
	}
	if got := calcErrorLevel(math.Inf(1)); got != 1 {
		t.Errorf("calcErrorLevel(+Inf) = %v, want 1", got)
	}
}

// TestHearUnusableTxRangeFallsBack: a relayed range that is not a positive
// number is treated exactly like no range at all.
func TestHearUnusableTxRangeFallsBack(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	p := speaker(150, 20, "52.1")
	want := Hear(self, p, radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(want.Radios) != 1 {
		t.Fatalf("baseline: want one radio path, got %+v", want.Radios)
	}
	for _, rng := range []float64{math.NaN(), math.Inf(-1), -5, 0} {
		got := Hear(self, p, radios, map[string]float64{"52.1": rng}, nil, nil,
			Intercom{}, Propagation{}, Spectator{})
		if len(got.Radios) != 1 || got.Radios[0].ErrorLevel != want.Radios[0].ErrorLevel {
			t.Errorf("range %v: radios %+v, want the fallback's %+v", rng, got.Radios, want.Radios)
		}
	}
}

// TestHearNaNDistanceIsOutOfRange: a position that is not a number puts the
// speaker out of radio range rather than at an undefined one.
func TestHearNaNDistanceIsOutOfRange(t *testing.T) {
	self := aliveSelf(Vec3{math.NaN(), 0, 0}, "52.1")
	rc := Hear(self, speaker(150, 20, "52.1"), []Radio{swRadio("52.1")},
		map[string]float64{"52.1": 5000}, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 0 {
		t.Fatalf("want no radio path at a NaN distance, got %+v", rc.Radios)
	}
}

// TestSpeakerPathUnusableTxRangeFallsBack is the loudspeaker half of the same
// guard: the listener owns no radio, so the relayed range is all there is.
func TestSpeakerPathUnusableTxRangeFallsBack(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(150, 20, "52.1")
	spk := []SpeakerRadio{{ID: "s1", Pos: Vec3{1, 0, 0}, Frequencies: []string{"52.1"}, Range: 30}}
	want := Hear(self, p, nil, nil, nil, spk, Intercom{}, Propagation{}, Spectator{})
	if len(want.Speakers) != 1 {
		t.Fatalf("baseline: want one speaker path, got %+v", want.Speakers)
	}
	got := Hear(self, p, nil, map[string]float64{"52.1": math.NaN()}, nil, spk,
		Intercom{}, Propagation{}, Spectator{})
	if len(got.Speakers) != 1 || got.Speakers[0].ErrorLevel != want.Speakers[0].ErrorLevel {
		t.Fatalf("NaN range: %+v, want the fallback's %+v", got.Speakers, want.Speakers)
	}
}

// TestHearUnusableSpeakDistanceFallsBack: a relayed speak distance that is not
// a positive number is heard at the default range, not with a NaN gain.
func TestHearUnusableSpeakDistanceFallsBack(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	want := directOf(self, speaker(10, DefaultSpeakDistance))
	for _, sd := range []float64{math.NaN(), math.Inf(-1), -1, 0} {
		if got := directOf(self, speaker(10, sd)); got != want {
			t.Errorf("speak distance %v: gain %v, want the default's %v", sd, got, want)
		}
	}
}
