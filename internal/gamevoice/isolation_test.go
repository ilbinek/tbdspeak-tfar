package gamevoice

import (
	"math"
	"testing"
)

// Vehicle isolation, ported from TFAR's direct-speech block at
// ts/src/plugin.cpp:558-571 and the filter constructor at
// ts/src/clientData.hpp:187-196.
//
// These drive Hear rather than directReach, so they pin the behaviour a
// listener actually gets, and they recompute upstream's arithmetic
// independently rather than asserting against our own constants.

// sealed builds a vehicle descriptor with the given id and isolation amount.
// (inVehicle in intercom_test.go builds one by intercom slot instead.)
func sealed(id string, isolation float64) *Vehicle {
	return &Vehicle{ID: id, Isolation: isolation}
}

// isolatedSelf is an alive listener sitting in the given vehicle.
func isolatedSelf(pos Vec3, v *Vehicle) Self {
	s := aliveSelf(pos)
	s.Vehicle = v
	return s
}

// hearDirect is the direct gain and low-pass corner Hear resolves for p.
func hearDirect(self Self, p Player) (float64, float64) {
	rc := Hear(self, p, nil, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	return rc.DirectGain, rc.DirectLowPassHz
}

// TestFullIsolationSilences is the headline case, and it is more absolute than
// "muffled": a Tank's isolation of 1.0 clamps the loss to 0.99, which scales the
// speak range to 20 * 0.01 = 0.2 m. volumeAttenuation floors at twice that, so
// anyone more than ~0.4 m outside the hull hears *nothing at all*.
//
// That is upstream's behaviour and not an artefact of the clamp being ported
// wrong — it is what makes a sealed tank sealed. Before this landed, the same
// crew were indistinguishable from someone standing in the open.
func TestFullIsolationSilences(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(3, 20)
	p.Vehicle = sealed("tank1", 1.0) // Tank, CfgVehicles.hpp

	gain, hz := hearDirect(self, p)
	if gain != 0 {
		t.Fatalf("tank crew at 3m: gain %v, want silence", gain)
	}
	// The corner is still resolved, and is 20000*0.01/4 at the clamp. Nothing
	// audible passes through it here, but the value is what a lower-isolation
	// vehicle interpolates toward, so a wrong clamp would show up as a wrong
	// corner rather than only as wrong silence.
	if want := 50.0; math.Abs(hz-want) > 1e-9 {
		t.Fatalf("tank: low-pass %v Hz, want %v", hz, want)
	}
}

// TestPartialIsolationMufflesWithoutSilencing is the audible regime. Most of
// TFAR's fleet sits well below 1.0 — Car/Air/SDV 0.1, Heli_Transport_01 0.3,
// Truck 0.4 — and those crews are heard, quieter and duller.
func TestPartialIsolationMufflesWithoutSilencing(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	openGain, openHz := hearDirect(self, speaker(3, 20))
	if openHz != 0 {
		t.Fatalf("open air: low-pass %v Hz, want none", openHz)
	}

	for _, tc := range []struct {
		name string
		loss float64
	}{
		{"Car", 0.1}, {"Heli_Transport_01", 0.3}, {"Truck", 0.4},
	} {
		p := speaker(3, 20)
		p.Vehicle = sealed("v1", tc.loss)
		gain, hz := hearDirect(self, p)

		if gain <= 0 {
			t.Fatalf("%s at 3m: gain %v, want audible", tc.name, gain)
		}
		if gain >= openGain {
			t.Fatalf("%s at 3m: gain %v, want below the open-air %v", tc.name, gain, openGain)
		}
		if want := 20000 * (1 - tc.loss) / 4; math.Abs(hz-want) > 1e-9 {
			t.Fatalf("%s: low-pass %v Hz, want %v", tc.name, hz, want)
		}
	}
}

// TestIsolationShrinksSpeakRange pins the half of upstream's formula that is
// easiest to miss. The gain is
//
//	volumeAttenuation(d, true, voiceVolume, 1-loss) * pow(1-loss, 1.2)
//
// and that fourth argument multiplies maxDistance *inside* volumeAttenuation
// (helpers.hpp:122-124). Porting only the pow term leaves a tank crew audible
// far too far at a plausible-sounding level, which no listening test would
// reliably catch.
func TestIsolationShrinksSpeakRange(t *testing.T) {
	const loss = 0.4 // Truck
	self := aliveSelf(Vec3{0, 0, 0})
	for _, d := range []float64{2, 5, 10, 15} {
		p := speaker(d, 20)
		p.Vehicle = sealed("truck1", loss)
		got, _ := hearDirect(self, p)

		// Recomputed from upstream's formula, not from ours. The wantAtten factor
		// is the X3DAudio curve, which applies to this branch too: plugin.cpp:569
		// sets the scalar and then :583 runs applyILD over the same buffer
		// whichever branch produced it, so an isolated speaker is attenuated
		// twice. Note the curve reads the *unscaled* 20 m — CurveDistanceScaler
		// comes from voiceVolume (helpers.cpp:109), which isolation never touches.
		want := math.Pow(10, ((d/(20*(1-loss)*2))*-60)/20)
		want = wantAtten(d, 20) * math.Min(1, want) * math.Pow(1-loss, 1.2)
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("truck at %.0fm: gain %v, want %v", d, got, want)
		}

		// And it must be strictly below what the pow term alone would give.
		powOnly := wantAtten(d, 20) * math.Pow(1-loss, 1.2)
		if got >= powOnly {
			t.Fatalf("truck at %.0fm: gain %v is not below the pow-only %v — "+
				"the range scaling is missing", d, got, powOnly)
		}
	}
}

// TestIsolationAndOcclusionAreMutuallyExclusive pins upstream's if/else. A
// future change that let both filters apply at once would be inaudible in
// isolation and wrong in every mission.
func TestIsolationAndOcclusionAreMutuallyExclusive(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})

	// Occluded but not isolated: the occlusion cutoff stands.
	p := speaker(5, 20)
	p.ObjectInterception = 2
	p.OcclusionCutoffHz = 1200
	if _, hz := hearDirect(self, p); hz != 1200 {
		t.Fatalf("occluded, no vehicle: low-pass %v Hz, want the occlusion 1200", hz)
	}

	// Isolated *and* occluded: the isolation corner replaces it outright.
	p.Vehicle = sealed("heli1", 0.3) // Heli_Transport_01
	_, hz := hearDirect(self, p)
	if want := 20000 * (1 - 0.3) / 4; math.Abs(hz-want) > 1e-9 {
		t.Fatalf("isolated and occluded: low-pass %v Hz, want the isolation %v", hz, want)
	}
	if hz == 1200 {
		t.Fatal("isolated and occluded: occlusion cutoff won, want isolation")
	}
}

// TestIsolationDoesNotMoveTheCutoff pins that the distance at which an isolated
// speaker disappears is the *unscaled* one. Isolation shrinks the falloff — that
// is TestIsolationShrinksSpeakRange above — but both of upstream's cutoffs read
// the range before the shrink: the gate because it is evaluated outside the
// vehicle branch (plugin.cpp:546), and the X3DAudio curve because
// CurveDistanceScaler is set from voiceVolume (helpers.cpp:109).
//
// The curve is the binding one at stock ranges, so that is what this
// discriminates on, and the loss has to be small for it to discriminate at all.
// At loss 0.05 an unscaled curve ends at 1.25 x 20 = 25 m against a scaled
// 1.25 x 19 = 23.75 m, so 24.5 m separates the two hypotheses.
func TestIsolationDoesNotMoveTheCutoff(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(24.5, 20)
	p.Vehicle = sealed("car1", 0.05)
	if gain, _ := hearDirect(self, p); gain <= 0 {
		t.Fatal("isolated speaker at 24.5m: silent, want audible — the cutoff was scaled too")
	}
	// And just past the unscaled cutoff they are cut, isolated or not.
	p.Pos = Vec3{26, 0, 0}
	if gain, _ := hearDirect(self, p); gain != 0 {
		t.Fatalf("isolated speaker at 26m: gain %v, want 0", gain)
	}
}

// TestSameVehicleBypassesIsolation: two people inside the same hull hear each
// other unfiltered, however isolating that hull is from outside.
func TestSameVehicleBypassesIsolation(t *testing.T) {
	self := isolatedSelf(Vec3{0, 0, 0}, sealed("tank1", 1.0))
	p := speaker(2, 20)
	p.Vehicle = sealed("tank1", 1.0)

	gain, hz := hearDirect(self, p)
	openGain, _ := hearDirect(aliveSelf(Vec3{0, 0, 0}), speaker(2, 20))
	if math.Abs(gain-openGain) > 1e-9 {
		t.Fatalf("same tank: gain %v, want the unfiltered %v", gain, openGain)
	}
	if hz != 0 {
		t.Fatalf("same tank: low-pass %v Hz, want none", hz)
	}
}

// TestIsolationIsSymmetricAcrossTheHull: sitting inside while they stand
// outside costs the same as the reverse. The hull is between you either way,
// and upstream sums both descriptors rather than reading only the speaker's.
func TestIsolationIsSymmetricAcrossTheHull(t *testing.T) {
	tank := sealed("tank1", 1.0)

	inside := isolatedSelf(Vec3{0, 0, 0}, tank)
	outsideGain, outsideHz := hearDirect(inside, speaker(3, 20))

	p := speaker(3, 20)
	p.Vehicle = tank
	insideGain, insideHz := hearDirect(aliveSelf(Vec3{0, 0, 0}), p)

	if math.Abs(outsideGain-insideGain) > 1e-9 || outsideHz != insideHz {
		t.Fatalf("listener inside gave (%v, %v Hz), speaker inside gave (%v, %v Hz); want equal",
			outsideGain, outsideHz, insideGain, insideHz)
	}
}

// TestIsolationSumsBothVehicles: two different sealed vehicles stack, up to
// upstream's 0.99 clamp.
func TestIsolationSumsBothVehicles(t *testing.T) {
	self := isolatedSelf(Vec3{0, 0, 0}, sealed("car1", 0.1))
	p := speaker(3, 20)
	p.Vehicle = sealed("truck1", 0.4)

	_, hz := hearDirect(self, p)
	if want := 20000 * (1 - 0.5) / 4; math.Abs(hz-want) > 1e-9 {
		t.Fatalf("car + truck: low-pass %v Hz, want %v (loss 0.5)", hz, want)
	}

	// Two tanks would sum to 2.0; the clamp holds it at 0.99.
	self = isolatedSelf(Vec3{0, 0, 0}, sealed("tankA", 1.0))
	p.Vehicle = sealed("tankB", 1.0)
	if _, hz = hearDirect(self, p); math.Abs(hz-50) > 1e-9 {
		t.Fatalf("two tanks: low-pass %v Hz, want the clamped 50", hz)
	}
}

// TestTurnedOutIsNotIsolated: a commander with their head out of the hatch is
// not isolated at all. TFAR sends the literal "turnout" in place of the amount
// (fnc_vehicleId.sqf:49); the bridge decodes it to isolation 0 and sets the
// flag, and this pins that the flag alone is enough on this side.
func TestTurnedOutIsNotIsolated(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(3, 20)
	// Isolation deliberately non-zero: TurnedOut must win on its own, so a
	// change to the bridge's decoding cannot quietly re-isolate a hatch.
	p.Vehicle = &Vehicle{ID: "tank1", Isolation: 1.0, TurnedOut: true}

	gain, hz := hearDirect(self, p)
	openGain, _ := hearDirect(self, speaker(3, 20))
	if math.Abs(gain-openGain) > 1e-9 {
		t.Fatalf("turned out: gain %v, want the unfiltered %v", gain, openGain)
	}
	if hz != 0 {
		t.Fatalf("turned out: low-pass %v Hz, want none", hz)
	}
}

// TestLowIsolationIsBypassed pins upstream's `vehicleVolumeLoss < 0.01` test:
// below it the vehicle does not isolate and the occlusion filter stands.
func TestLowIsolationIsBypassed(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(5, 20)
	p.OcclusionCutoffHz = 1600
	p.Vehicle = sealed("parachute1", 0.005) // Parachute is 0; this is under the floor

	if _, hz := hearDirect(self, p); hz != 1600 {
		t.Fatalf("loss below the bypass floor: low-pass %v Hz, want the occlusion 1600", hz)
	}
}

// TestSpectatorsAreNotIsolated: the pure-spectator path bypasses the
// direct-speech block upstream, and the addon reports "no" vehicle for every
// spectator anyway. Two dead players hear each other flat, at any distance.
func TestSpectatorsAreNotIsolated(t *testing.T) {
	self := Self{Pos: Vec3{0, 0, 0}, IsAlive: false, Vehicle: sealed("tank1", 1.0)}
	p := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, Vehicle: sealed("tank2", 1.0)}

	gain, hz := hearDirect(self, p)
	if gain != 1 {
		t.Fatalf("two spectators: gain %v, want 1", gain)
	}
	if hz != 0 {
		t.Fatalf("two spectators: low-pass %v Hz, want none", hz)
	}
}

// TestIsolationDoesNotTouchRadioOrIntercom: a hull between two people is not
// between their radios. Upstream filters only the direct buffer here — the
// radio paths are rendered from the untouched frame, and intercom explicitly
// never consults isolation (clientData.cpp:288-293).
func TestIsolationDoesNotTouchRadioOrIntercom(t *testing.T) {
	slot := 0
	self := isolatedSelf(Vec3{0, 0, 0}, &Vehicle{ID: "tank1", Isolation: 1.0, IntercomSlot: &slot})
	self.MonitoredFrequencies = []string{"100"}

	// Radio: a different, equally sealed vehicle, keying a monitored net.
	p := speaker(3, 20, "100")
	p.Vehicle = sealed("tank2", 1.0)
	radios := []Radio{{Frequency: "100", Kind: KindSW, Volume: 1, Range: 3000}}
	rc := Hear(self, p, radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("radio paths %d, want 1", len(rc.Radios))
	}
	if rc.Radios[0].Volume != 1 {
		t.Fatalf("radio volume %v, want the unattenuated 1", rc.Radios[0].Volume)
	}

	// Intercom: same vehicle, same slot, not keying.
	q := speaker(3, 20)
	q.Vehicle = &Vehicle{ID: "tank1", Isolation: 1.0, IntercomSlot: &slot}
	rc = Hear(self, q, nil, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if rc.Intercom == nil {
		t.Fatal("intercom path missing")
	}
	if rc.Intercom.Gain != defaultIntercomVolume {
		t.Fatalf("intercom gain %v, want the flat %v", rc.Intercom.Gain, defaultIntercomVolume)
	}
}

// A radio playing out loud in a vehicle is behind its hull, as a voice is.
func TestIsolationMufflesARadioPlayingOutLoud(t *testing.T) {
	p := speaker(100, 20, "52.1")
	hear := func(mine, theirs *Vehicle, d float64) []SpeakerRadioPath {
		self := aliveSelf(Vec3{0, 0, 0})
		self.Vehicle = mine
		sp := speakerAt(d, 20, "52.1")
		sp.Vehicle = theirs
		return Hear(self, p, nil, nil, nil, []SpeakerRadio{sp}, Intercom{}, Propagation{}, Spectator{}).Speakers
	}
	open := hear(nil, nil, 5)[0]
	if open.LowPassHz != 0 {
		t.Fatalf("filtered at %v Hz with nothing in between", open.LowPassHz)
	}
	truck := sealed("2:70", 0.4)
	for name, got := range map[string][]SpeakerRadioPath{"it is in one": hear(nil, truck, 5), "we are in one": hear(truck, nil, 5)} {
		// volumeAttenuation(5, 20*0.6) * 0.6^1.2, and 20000*0.6/4 Hz.
		want := volumeAttenuation(5, 12) * math.Pow(0.6, 1.2)
		if len(got) != 1 || math.Abs(got[0].Gain-want) > 1e-12 || math.Abs(got[0].LowPassHz-3000) > 1e-9 {
			t.Fatalf("%s: %+v, want gain %v at 3000 Hz", name, got, want)
		}
	}
	if got := hear(truck, sealed("2:70", 0.4), 5)[0]; got.Gain != open.Gain || got.LowPassHz != 0 {
		t.Fatalf("inside the same truck: %+v", got)
	}
	if got := hear(sealed("1:1", 1), nil, 5); len(got) != 0 {
		t.Fatalf("heard through a closed tank: %+v", got)
	}
}
