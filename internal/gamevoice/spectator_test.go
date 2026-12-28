package gamevoice

import "testing"

// The spectator settings are TFAR's muteSpectators, spectatorCanHearFriendlies
// and spectatorNotHearEnemies (settings.hpp:20-31), applied upstream at
// plugin.cpp:506-517. They bind only while the *listener* is a spectator, and
// each can only ever take a speaker away — never add or attenuate one.

// spectating builds a listener who is dead and flagged spectator by the mission,
// which is the state all three settings key on.
func spectating(mon ...string) Self {
	return Self{Pos: Vec3{0, 0, 0}, IsAlive: false, IsSpectator: true,
		MonitoredFrequencies: mon}
}

// otherSpectator is a remote player in the same state, close enough that
// distance plays no part.
func otherSpectator(d float64) Player {
	return Player{Pos: Vec3{d, 0, 0}, IsAlive: false, IsSpectator: true,
		SpeakDistance: 20}
}

// living is a remote player still alive, at a distance well inside earshot.
func living(d float64, enemy bool) Player {
	return Player{Pos: Vec3{d, 0, 0}, IsAlive: true, IsEnemy: enemy,
		SpeakDistance: 20}
}

func heard(self Self, p Player, sp Spectator) Reception {
	return Hear(self, p, nil, nil, nil, nil, Intercom{}, Propagation{}, sp)
}

func boolp(b bool) *bool { return &b }

// TestZeroSpectatorHearsEveryone pins the default. TFAR ships muteSpectators
// false, spectatorCanHearFriendlies true and spectatorNotHearEnemies false, so
// the zero Spectator must change nothing — which is also what makes the argument
// safe to leave at Spectator{} in every other test in this package.
func TestZeroSpectatorHearsEveryone(t *testing.T) {
	self := spectating()
	for _, p := range []Player{otherSpectator(500), living(5, false), living(5, true)} {
		if g := heard(self, p, Spectator{}).DirectGain; g <= 0 {
			t.Fatalf("default settings: gain %v for %+v, want audible", g, p)
		}
	}
}

// TestMuteSpectatorsSilencesOtherSpectators is the headline case: upstream's
// plugin.cpp:506, which nulls the buffer outright rather than attenuating.
func TestMuteSpectatorsSilencesOtherSpectators(t *testing.T) {
	self := spectating()
	rc := heard(self, otherSpectator(500), Spectator{MuteOthers: true})
	if rc.DirectGain != 0 {
		t.Fatalf("muted spectator: direct gain %v, want 0", rc.DirectGain)
	}
	// The mute is total, not just a direct-path one. A spectator gets no in-head
	// radio anyway, but a speaker-mode radio is a world sound that would
	// otherwise still reach them — see TestSpectatorHearsSpeakerRadio.
	if len(rc.Speakers) != 0 {
		t.Fatalf("muted spectator: %d speaker paths, want 0", len(rc.Speakers))
	}
	// Living players are untouched by this setting.
	if g := heard(self, living(5, false), Spectator{MuteOthers: true}).DirectGain; g <= 0 {
		t.Fatalf("muteSpectators: living friendly gain %v, want audible", g)
	}
}

// TestMuteSpectatorsIsTotal pins that the mute beats even a speaker-mode radio
// standing right next to the listener, which is the one path a spectator can
// otherwise hear a transmission on.
func TestMuteSpectatorsIsTotal(t *testing.T) {
	self := spectating("52.1")
	p := otherSpectator(500)
	p.TxFrequencies = []string{"52.1"}
	spk := []SpeakerRadio{{ID: "r1", Pos: Vec3{2, 0, 0},
		Frequencies: []string{"52.1"}, Range: 20}}
	rc := Hear(self, p, []Radio{{Kind: KindSW, Frequency: "52.1", Volume: 1}},
		nil, nil, spk, Intercom{}, Propagation{}, Spectator{MuteOthers: true})
	if rc.DirectGain != 0 || len(rc.Radios) != 0 || len(rc.Speakers) != 0 ||
		rc.Intercom != nil {
		t.Fatalf("muted spectator heard something: %+v", rc)
	}
}

// TestSpectatorHearFriendlies covers spectatorCanHearFriendlies, whose default
// is true — so it is the only one of the three that silences by being turned
// *off*.
func TestSpectatorHearFriendlies(t *testing.T) {
	self := spectating()
	off := Spectator{HearFriendlies: boolp(false)}
	if g := heard(self, living(5, false), off).DirectGain; g != 0 {
		t.Fatalf("HearFriendlies=false: friendly gain %v, want 0", g)
	}
	// Enemies are governed by the other setting and stay audible.
	if g := heard(self, living(5, true), off).DirectGain; g <= 0 {
		t.Fatalf("HearFriendlies=false: enemy gain %v, want audible", g)
	}
	// So do other spectators: upstream reaches them through
	// isHearableInPureSpectator, which bypasses this test entirely (:514).
	if g := heard(self, otherSpectator(500), off).DirectGain; g <= 0 {
		t.Fatalf("HearFriendlies=false: spectator gain %v, want audible", g)
	}
}

// TestSpectatorHearEnemies covers spectatorNotHearEnemies, inverted to the
// positive sense on the bridge side (see extState.spectatorSettingsLocked).
func TestSpectatorHearEnemies(t *testing.T) {
	self := spectating()
	off := Spectator{HearEnemies: boolp(false)}
	if g := heard(self, living(5, true), off).DirectGain; g != 0 {
		t.Fatalf("HearEnemies=false: enemy gain %v, want 0", g)
	}
	if g := heard(self, living(5, false), off).DirectGain; g <= 0 {
		t.Fatalf("HearEnemies=false: friendly gain %v, want audible", g)
	}
	if g := heard(self, otherSpectator(500), off).DirectGain; g <= 0 {
		t.Fatalf("HearEnemies=false: spectator gain %v, want audible", g)
	}
}

// TestSpectatorSettingsIgnoredWhileAlive pins that none of the three touch a
// living listener. Upstream guards all of them on myClientData->isSpectating.
func TestSpectatorSettingsIgnoredWhileAlive(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	all := Spectator{MuteOthers: true, HearFriendlies: boolp(false),
		HearEnemies: boolp(false)}
	for _, p := range []Player{living(5, false), living(5, true)} {
		if g := heard(self, p, all).DirectGain; g <= 0 {
			t.Fatalf("living listener: gain %v for %+v, want audible", g, p)
		}
	}
	// A living listener still never hears a spectator, but that is the general
	// dead/alive rule in directReach, not these settings.
	if g := heard(self, otherSpectator(5), Spectator{}).DirectGain; g != 0 {
		t.Fatalf("living listener hearing a spectator: gain %v, want 0", g)
	}
}

// TestSpectatorSettingsNeedTheSpectatorFlag is why IsSpectator exists as a wire
// field of its own rather than being read off !IsAlive.
//
// Between the kill and the mission flagging you a spectator — seconds, or
// forever in a mission with no spectator script — TFAR_forceSpectator is false
// while you are plainly not alive. Upstream keys these settings on the flag, so
// a merely-dead player keeps hearing everyone. Folding the two together would
// make HearFriendlies=false deafen them outright, which is a far bigger change
// than the setting asks for.
func TestSpectatorSettingsNeedTheSpectatorFlag(t *testing.T) {
	dead := Self{Pos: Vec3{0, 0, 0}, IsAlive: false} // killed, not yet spectating
	all := Spectator{MuteOthers: true, HearFriendlies: boolp(false),
		HearEnemies: boolp(false)}
	if g := heard(dead, living(5, false), all).DirectGain; g <= 0 {
		t.Fatalf("dead-not-spectating: friendly gain %v, want audible", g)
	}
	// And they still hear other dead players at full volume, the pure-spectator
	// path in directReach, which keys on IsAlive by design.
	if g := heard(dead, otherSpectator(500), all).DirectGain; g != 1 {
		t.Fatalf("dead-not-spectating: spectator gain %v, want 1", g)
	}
}

// TestSelfMuted pins the deviation from TFAR: muteSpectators also gates the
// listener's own microphone. Upstream applies the setting only in the playback
// callback, so a spectator with the box ticked keeps transmitting and is heard
// by every spectator without it — see State.SelfMuted.
func TestSelfMuted(t *testing.T) {
	mute := &Spectator{MuteOthers: true}
	cases := []struct {
		name string
		st   State
		want bool
	}{
		{"spectating with the setting on",
			State{Self: spectating(), Spectator: mute}, true},
		{"spectating with the setting off",
			State{Self: spectating(), Spectator: &Spectator{}}, false},
		{"spectating with no settings sent",
			State{Self: spectating()}, false},
		{"setting on but still alive",
			State{Self: aliveSelf(Vec3{0, 0, 0}), Spectator: mute}, false},
		{"setting on but dead without the spectator flag",
			State{Self: Self{IsAlive: false}, Spectator: mute}, false},
	}
	for _, tc := range cases {
		if got := tc.st.SelfMuted(); got != tc.want {
			t.Errorf("%s: SelfMuted() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
