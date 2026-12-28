package gamevoice

import "testing"

// Self.Unpositioned is TFAR 0.9.12's dead player: that addon measures every unit
// from the local player's eyes and stops rebasing them the moment you die, so a
// corpse is looking at absolute world coordinates from an origin of [0,0,0] and
// every distance it could compute is nonsense.
//
// Upstream's answer is not a fallback but the death mechanic itself:
// setMuteForDeadPlayers (plugin.cpp:1356) mutes every client the plugin has data
// for while you are dead, and leaves alone only the ones it has none for. The
// living hear the living, the dead hear the dead, and nothing crosses.

// unpositioned is a listener in that state: dead, and with no usable frame.
func unpositioned() Self {
	return Self{Pos: Vec3{0, 0, 0}, IsAlive: false, Unpositioned: true}
}

// TestUnpositionedHearsOtherSpectators pins the half that must survive. The
// afterlife channel is all a dead player has left, so the spectator-to-spectator
// rule has to settle before Unpositioned is ever consulted — which is why the
// case sits below it in directReach.
func TestUnpositionedHearsOtherSpectators(t *testing.T) {
	// Far enough away that any distance rule would have silenced them, proving
	// the case that fired was the spectator one and not an accident of geometry.
	rc := heard(unpositioned(), otherSpectator(9000), Spectator{})
	if rc.DirectGain != 1 {
		t.Fatalf("direct gain = %v, want 1 — the dead hear each other", rc.DirectGain)
	}
	if sp := Spatialize(unpositioned(), otherSpectator(9000)); sp != Centered() {
		t.Fatalf("spatial = %+v, want centred — there is nothing to pan against", sp)
	}
}

// TestUnpositionedCannotHearTheLiving is the other half, and the one that was
// wrong: it played the living at full volume, which is neither TFAR's behaviour
// nor TBDSpeak's own on 1.0.
func TestUnpositionedCannotHearTheLiving(t *testing.T) {
	// Standing right next to the corpse. The coordinates say so and they are
	// worthless; the answer must not depend on where the garbage lands.
	rc := heard(unpositioned(), living(1, false), Spectator{})
	if rc.DirectGain != 0 {
		t.Fatalf("direct gain = %v, want 0 — a dead 0.9.12 listener hears no living player",
			rc.DirectGain)
	}
	if len(rc.Radios) != 0 || rc.Intercom != nil {
		t.Fatalf("the dead get no radio and no intercom: %+v", rc)
	}
}

// TestUnpositionedHearsNoLoudspeaker pins the world-sound path. A radio playing
// out loud normally reaches a spectator the way in-world speech does, but every
// gate on it is a distance, so it goes with the rest.
func TestUnpositionedHearsNoLoudspeaker(t *testing.T) {
	p := living(1, false)
	p.TxFrequencies = []string{"52.1"}
	speakers := []SpeakerRadio{{
		ID: "r0", Pos: Vec3{1, 0, 0}, Frequencies: []string{"52.1"}, Range: 100,
	}}
	rc := Hear(unpositioned(), p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 0 {
		t.Fatalf("speaker paths = %+v, want none", rc.Speakers)
	}
	// The same scene with a usable frame does produce one, so the test above is
	// pinning Unpositioned rather than a broken fixture.
	live := Self{Pos: Vec3{0, 0, 0}, IsAlive: true}
	if rc := Hear(live, p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) == 0 {
		t.Fatal("fixture is wrong: a living listener should hear this loudspeaker")
	}
}

// TestUnpositionedIsNeverSetOnAWorkingFrame pins that none of this reaches 1.0,
// where a spectator has real coordinates and hears the living positionally under
// the spectator settings.
func TestUnpositionedIsNeverSetOnAWorkingFrame(t *testing.T) {
	spectator := Self{Pos: Vec3{0, 0, 0}, IsAlive: false, IsSpectator: true}
	if rc := heard(spectator, living(5, false), Spectator{}); rc.DirectGain <= 0 {
		t.Fatalf("a 1.0 spectator hears a living player 5 m away: gain = %v", rc.DirectGain)
	}
}
