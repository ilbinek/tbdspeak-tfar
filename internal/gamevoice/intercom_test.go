package gamevoice

import "testing"

// inVehicle builds a vehicle descriptor on a given intercom slot. Pass
// noIntercomSlot for a vehicle whose intercom the unit is not on.
func inVehicle(id string, slot int) *Vehicle {
	return &Vehicle{ID: id, IntercomSlot: &slot}
}

// crewSelf is the local player, alive, in a vehicle on an intercom slot.
func crewSelf(id string, slot int) Self {
	s := aliveSelf(Vec3{0, 0, 0})
	s.Vehicle = inVehicle(id, slot)
	return s
}

// crewMate is a remote player at distance d, in a vehicle on an intercom slot
// and not keying any radio.
func crewMate(d float64, id string, slot int) Player {
	p := speaker(d, 20)
	p.Vehicle = inVehicle(id, slot)
	return p
}

func intercomOf(self Self, p Player, ic Intercom) *IntercomPath {
	return Hear(self, p, nil, nil, nil, nil, ic, Propagation{}, Spectator{}).Intercom
}

func TestIntercomSameVehicleSameSlot(t *testing.T) {
	ic := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:390", 0), Intercom{})
	if ic == nil {
		t.Fatal("crew in the same vehicle on the same slot must hear each other")
	}
	if ic.VehicleID != "2:390" || ic.Slot != 0 {
		t.Fatalf("path = %+v, want vehicle 2:390 slot 0", ic)
	}
	// TFAR passes intercomVolume to processRadioEffect untouched — no volume
	// curve, and none of the distance attenuation a radio gets.
	if ic.Gain != defaultIntercomVolume {
		t.Fatalf("Gain = %v, want TFAR's default %v", ic.Gain, defaultIntercomVolume)
	}
}

func TestIntercomDifferentSlotIsSilent(t *testing.T) {
	// Cargo (0) and Crew (1) are separate channels in the same vehicle.
	if ic := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:390", 1), Intercom{}); ic != nil {
		t.Fatalf("different intercom channels must not connect: %+v", ic)
	}
}

func TestIntercomDifferentVehicleIsSilent(t *testing.T) {
	if ic := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:391", 0), Intercom{}); ic != nil {
		t.Fatalf("two vehicles on slot 0 do not share an intercom: %+v", ic)
	}
}

// TestIntercomSlotMinusOneIsSilent covers a vehicle with no intercom at all, and
// the "Disabled" ACE self-action, both of which send slot -1. Equal slots are not
// enough — TFAR tests intercomSlot != -1 explicitly, or every pair of players in
// intercom-less vehicles of the same netID would be connected.
func TestIntercomSlotMinusOneIsSilent(t *testing.T) {
	self := crewSelf("2:390", noIntercomSlot)
	if ic := intercomOf(self, crewMate(3, "2:390", noIntercomSlot), Intercom{}); ic != nil {
		t.Fatalf("slot -1 is not an intercom channel: %+v", ic)
	}
}

// TestIntercomMissingSlotIsSilent pins the reason IntercomSlot is a pointer: slot
// 0 is a real channel, so an integration that omits the field must not land
// everyone on Cargo together.
func TestIntercomMissingSlotIsSilent(t *testing.T) {
	self := crewSelf("2:390", 0)
	p := speaker(3, 20)
	p.Vehicle = &Vehicle{ID: "2:390"}
	if ic := intercomOf(self, p, Intercom{}); ic != nil {
		t.Fatalf("an omitted slot must not read as slot 0: %+v", ic)
	}
}

// TestIntercomOnFootIsSilent covers the "no" descriptor TFAR sends for a unit
// that is neither in a vehicle nor on an external intercom, and for spectators.
func TestIntercomOnFootIsSilent(t *testing.T) {
	self := crewSelf("2:390", 0)
	slot := 0
	onFoot := speaker(3, 20)
	onFoot.Vehicle = &Vehicle{ID: "no", IntercomSlot: &slot}
	if ic := intercomOf(self, onFoot, Intercom{}); ic != nil {
		t.Fatalf(`the "no" descriptor is not a vehicle: %+v`, ic)
	}
	if ic := intercomOf(self, speaker(3, 20), Intercom{}); ic != nil {
		t.Fatalf("a player with no vehicle at all is not on any intercom: %+v", ic)
	}
	// And the listener on foot hears no one's intercom.
	if ic := intercomOf(aliveSelf(Vec3{0, 0, 0}), crewMate(3, "2:390", 0), Intercom{}); ic != nil {
		t.Fatalf("a listener on foot is on no intercom: %+v", ic)
	}
}

// TestIntercomIgnoresDistance is the headline property, and the one most likely
// to be "fixed" by mistake. TFAR gives intercom no distance attenuation, no range
// cutoff and no position at all (plugin.cpp:710-726). The external-intercom
// addon's 5 m phone and 15 m wireless limits are enforced in SQF, which simply
// stops sending the descriptor — the plugin never measures anything.
func TestIntercomIgnoresDistance(t *testing.T) {
	near := intercomOf(crewSelf("2:390", 0), crewMate(1, "2:390", 0), Intercom{})
	far := intercomOf(crewSelf("2:390", 0), crewMate(10000, "2:390", 0), Intercom{})
	if near == nil || far == nil {
		t.Fatalf("intercom must not be range-gated: near %+v far %+v", near, far)
	}
	if near.Gain != far.Gain {
		t.Fatalf("intercom gain must not vary with distance: %v at 1 m, %v at 10 km",
			near.Gain, far.Gain)
	}
}

// TestIntercomSuppressedWhileSenderKeysRadio pins clientData.cpp:283 — the gate
// is `currentTransmittingTangentOverType == LISTEN_TO_NONE` on the *sender*.
// While they key a radio they fall back to direct speech only.
func TestIntercomSuppressedWhileSenderKeysRadio(t *testing.T) {
	p := crewMate(3, "2:390", 0)
	p.TxFrequencies = []string{"52.1"}
	if ic := intercomOf(crewSelf("2:390", 0), p, Intercom{}); ic != nil {
		t.Fatalf("a speaker keying a radio is not on the intercom: %+v", ic)
	}
}

// TestIntercomNotSuppressedWhileListenerKeys is the other half of the same rule,
// and the asymmetry is deliberate: TFAR's full_duplex setting and
// getCurrentTransmittingRadio govern the radio paths only, never intercom, so
// holding your own PTT never deafens you to the crew.
func TestIntercomNotSuppressedWhileListenerKeys(t *testing.T) {
	self := crewSelf("2:390", 0)
	self.MonitoredFrequencies = []string{"52.1"}
	if ic := intercomOf(self, crewMate(3, "2:390", 0), Intercom{}); ic == nil {
		t.Fatal("the listener's own transmit state must not gate intercom")
	}
}

func TestIntercomDisabledBySetting(t *testing.T) {
	off := false
	ic := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:390", 0),
		Intercom{Enabled: &off})
	if ic != nil {
		t.Fatalf("intercomEnabled=false must silence the intercom: %+v", ic)
	}
}

// TestIntercomVolumeFromSettings checks the volume is taken as given rather than
// pushed through the radio volume curve, and that a missing one falls back to
// TFAR's default instead of muting — the same rule RadioVolume follows.
func TestIntercomVolumeFromSettings(t *testing.T) {
	ic := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:390", 0),
		Intercom{Volume: 0.45})
	if ic == nil || ic.Gain != 0.45 {
		t.Fatalf("Gain = %+v, want the configured 0.45 verbatim", ic)
	}
	zero := intercomOf(crewSelf("2:390", 0), crewMate(3, "2:390", 0),
		Intercom{Volume: 0})
	if zero == nil || zero.Gain != defaultIntercomVolume {
		t.Fatalf("an unset volume must default, not mute: %+v", zero)
	}
}

// TestIntercomCoexistsWithDirectSpeech pins the additive mix: TFAR copies the
// buffer before the direct-speech branch and mixIntoAdditive's the intercom on
// top (plugin.cpp:532, :728), so crew in a vehicle hear each other twice.
func TestIntercomCoexistsWithDirectSpeech(t *testing.T) {
	rc := Hear(crewSelf("2:390", 0), crewMate(3, "2:390", 0), nil, nil, nil, nil,
		Intercom{}, Propagation{}, Spectator{})
	if rc.DirectGain <= 0 {
		t.Fatalf("direct speech must survive alongside intercom: %v", rc.DirectGain)
	}
	if rc.Intercom == nil {
		t.Fatal("intercom must not replace direct speech")
	}
}

// TestIntercomDeniedToTheDead keeps the intercom on the same side of the death
// model as the other in-head paths. Upstream reaches this by other means — the
// addon sends "no" for a spectator — but our death model is faster than the
// descriptor, so the gate is explicit.
func TestIntercomDeniedToTheDead(t *testing.T) {
	dead := crewSelf("2:390", 0)
	dead.IsAlive = false
	if ic := intercomOf(dead, crewMate(3, "2:390", 0), Intercom{}); ic != nil {
		t.Fatalf("a dead listener hears no intercom: %+v", ic)
	}
	corpse := crewMate(3, "2:390", 0)
	corpse.IsAlive = false
	if ic := intercomOf(crewSelf("2:390", 0), corpse, Intercom{}); ic != nil {
		t.Fatalf("a dead speaker is not on the intercom: %+v", ic)
	}
}

// TestIntercomDuckNeverFires pins the upstream bug rather than a behaviour, so
// that a later reading of "duck intercom while receiving long range" is a
// deliberate change and not an accident.
//
// TFAR's duck scans the same sender's listed_info for a long-range entry
// (plugin.cpp:718-724), but an intercom entry is only emplaced when that sender
// is not keying a radio (clientData.cpp:283) and a long-range entry requires that
// they are. One sender therefore never has both, and Setting::intercomDucking is
// unreachable — here as upstream.
func TestIntercomDuckNeverFires(t *testing.T) {
	self := crewSelf("2:390", 0)
	self.MonitoredFrequencies = []string{"52.1"}
	radios := []Radio{{Frequency: "52.1", Kind: KindLR, Volume: 1, Range: 20000}}

	// A crewmate keying the long-range radio we monitor: the only configuration
	// that could produce both an intercom path and an LR path.
	p := crewMate(10, "2:390", 0)
	p.TxFrequencies = []string{"52.1"}
	rc := Hear(self, p, radios, nil, nil, nil, Intercom{Ducking: 0.9}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("expected the LR path to be heard: %+v", rc.Radios)
	}
	if rc.Intercom != nil {
		t.Fatalf("keying a radio suppresses intercom, so the two never coexist "+
			"and the duck cannot fire: %+v", rc.Intercom)
	}

	// The same crewmate not keying: intercom at full, undicked gain.
	p.TxFrequencies = nil
	rc = Hear(self, p, radios, nil, nil, nil, Intercom{Ducking: 0.9}, Propagation{}, Spectator{})
	if rc.Intercom == nil || rc.Intercom.Gain != defaultIntercomVolume {
		t.Fatalf("intercom must be undicked with no LR arriving: %+v", rc.Intercom)
	}
}
