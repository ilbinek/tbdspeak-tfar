package gamevoice

import (
	"math"
	"testing"
)

func aliveSelf(pos Vec3, mon ...string) Self {
	return Self{Pos: pos, IsAlive: true, MonitoredFrequencies: mon}
}

// directOf is the direct-speech gain Hear computes for a speaker with no radios
// in play. Hear is the only reach model — these tests drive the direct half of
// it; the radio half is exercised in radio_test.go and by the two radio tests
// at the bottom of this file.
func directOf(self Self, p Player) float64 {
	return directOfPr(self, p, Propagation{})
}

// directOfPr is directOf under a given propagation policy, for the tests that
// exercise SpeakRangeScale and DirectLevelTrim.
func directOfPr(self Self, p Player, pr Propagation) float64 {
	return Hear(self, p, nil, nil, nil, nil, Intercom{}, pr, Spectator{}).DirectGain
}

// speaker builds an alive remote player at distance d (on the X axis) with the
// given speak range and optional transmit frequencies.
func speaker(d, speakDist float64, tx ...string) Player {
	return Player{Pos: Vec3{d, 0, 0}, IsAlive: true, SpeakDistance: speakDist,
		TxFrequencies: tx}
}

func floatPtr(v float64) *float64 { return &v }

// wantAtten is the reference TFAR direct-speech gain, rebuilt independently here
// so the tests pin upstream's behaviour rather than our transcription of it.
//
// TFAR's level does not come from volumeAttenuation directly: on the on-foot path
// that scalar call is commented out (plugin.cpp:554-557) and the buffer goes
// through at gain 1.0, leaving the 25-point volume curve TFAR hands X3DAudio
// (helpers.cpp:112-143) as the whole distance model. That curve's final point is
// {1.25, 0}, so a speaker is silent past 1.25x their range — earlier than the
// analytic curve's own 2x floor, and (for every stock voice mode) earlier than
// the `voiceVolume + 15` gate at plugin.cpp:546, which is folded in below as the
// second limit it is.
func wantAtten(d, maxDist float64) float64 {
	if d > maxDist+15 {
		return 0
	}
	// The function the curve is sampled from.
	att := func(x float64) float64 {
		if x <= 1 {
			return 1
		}
		g := math.Pow(10, ((x/(maxDist*2))*-60)/20)
		if g < 0.001 {
			return 0
		}
		return math.Min(1, g)
	}
	// The 25 points, in upstream's order: the origin, 19 samples one twentieth of
	// the range apart, then four compressed tail points and the terminating zero.
	step := maxDist / 20
	norms, gains := []float64{0}, []float64{1}
	for k := 1; k <= 19; k++ {
		norms = append(norms, 0.05*float64(k))
		gains = append(gains, att(step*float64(k)))
	}
	for i, mult := range []float64{20, 24, 28, 32} {
		norms = append(norms, 1.05+0.05*float64(i))
		gains = append(gains, att(step*mult))
	}
	norms, gains = append(norms, 1.25), append(gains, 0)

	n := d / maxDist
	if n <= 0 {
		return 1
	}
	if n >= 1.25 {
		return 0
	}
	for i := 1; i < len(norms); i++ {
		if n <= norms[i] {
			return gains[i-1] + (n-norms[i-1])/(norms[i]-norms[i-1])*(gains[i]-gains[i-1])
		}
	}
	return 0
}

func TestDirectFalloff(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	// 24 and 26 straddle a normal speaker's real 25 m cutoff. 30 and 45 used to be
	// audible here — and 34 used to be *required* to be, back when the gate was
	// believed to be what cut a speaker off.
	for _, d := range []float64{0, 1, 5, 10, 20, 24, 26, 30, 45} {
		got := directOf(self, speaker(d, 20))
		want := wantAtten(d, 20)
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("normal speaker at %.0fm: gain %v, want %v", d, got, want)
		}
	}
	// Sanity on the shape: full at the source, audible-but-quiet at the range,
	// silent beyond it.
	if g := directOf(self, speaker(0, 20)); g != 1 {
		t.Fatalf("at source: gain %v, want 1", g)
	}
	if g := directOf(self, speaker(24, 20)); g <= 0 {
		t.Fatalf("just inside the cutoff: gain %v, want audible", g)
	}
	if g := directOf(self, speaker(26, 20)); g != 0 {
		t.Fatalf("just past the cutoff: gain %v, want silence", g)
	}
}

// TestSpeakerModeSetsRange is the core requirement: the audible range follows
// the *speaker's* whisper/normal/yelling mode, independent of the listener.
func TestSpeakerModeSetsRange(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	const d = 8
	whisper := directOf(self, speaker(d, 5)) // TFAR_VOLUME_WHISPERING
	normal := directOf(self, speaker(d, 20)) // TFAR_VOLUME_NORMAL
	yell := directOf(self, speaker(d, 60))   // TFAR_VOLUME_YELLING
	if !(yell > normal && normal > whisper) {
		t.Fatalf("range must follow speaker mode: whisper %v normal %v yell %v",
			whisper, normal, yell)
	}
	// A whisper is inaudible at 11 m; a yell of the same distance carries.
	if g := directOf(self, speaker(11, 5)); g != 0 {
		t.Fatalf("whisper at 11m should be silent: gain %v", g)
	}
	if g := directOf(self, speaker(11, 60)); g <= 0 {
		t.Fatalf("yell at 11m should be audible: gain %v", g)
	}
}

func TestLivingDoNotHearDead(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	dead := Player{Pos: Vec3{1, 0, 0}, IsAlive: false, SpeakDistance: 20}
	if g := directOf(self, dead); g != 0 {
		t.Fatalf("dead speaker heard by the living: gain %v, want 0", g)
	}
}

// TestSpectatorsHearEachOther pins that two spectators hear each other at full
// volume no matter how far apart their frozen in-game positions are.
func TestSpectatorsHearEachOther(t *testing.T) {
	spectator := Self{Pos: Vec3{0, 0, 0}, IsAlive: false}
	other := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, SpeakDistance: 20}
	if g := directOf(spectator, other); g != 1 {
		t.Fatalf("spectator hearing a distant spectator: gain %v, want 1", g)
	}
}

// TestSpectatorHearsLivingByDistance pins that a spectator hears living players
// attenuated by distance, exactly like a living listener would.
func TestSpectatorHearsLivingByDistance(t *testing.T) {
	spectator := Self{Pos: Vec3{0, 0, 0}, IsAlive: false}
	for _, d := range []float64{1, 5, 20, 45} {
		got := directOf(spectator, speaker(d, 20))
		want := wantAtten(d, 20)
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("spectator hearing living at %.0fm: gain %v, want %v", d, got, want)
		}
	}
}

// The radio half of reception lives in radio_test.go, against Hear. The two
// tests that used to sit here asserted the retired Gain model — that a radio
// "ignores distance" and that dual hearing takes the louder of the two paths.
// Both were wrong: Hear applies the transmitter's range as a hard cutoff
// (TestHearRangeCutoff) and returns direct and radio as simultaneous paths
// rather than picking one (TestHearDirectAndRadioCoexist).

func TestDefaultSpeakDistance(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	// Speaker without a relayed range falls back to the normal range.
	if g := directOf(self, Player{Pos: Vec3{0, 0, 0}, IsAlive: true}); g != 1 {
		t.Fatalf("at source with default range: gain %v, want 1", g)
	}
	want := wantAtten(10, DefaultSpeakDistance)
	if g := directOf(self, Player{Pos: Vec3{10, 0, 0}, IsAlive: true}); math.Abs(g-want) > 1e-9 {
		t.Fatalf("default range at 10m: gain %v, want %v", g, want)
	}
	// Well beyond 1.25x the default range: silent.
	if g := directOf(self, Player{Pos: Vec3{2*DefaultSpeakDistance + 5, 0, 0}, IsAlive: true}); g != 0 {
		t.Fatalf("beyond default range: gain %v, want 0", g)
	}
}

// TestCannotSpeakIsSilent is the fast path for muting the dead. The game
// integration reports canSpeak per frame and drops it the instant a unit is
// killed, long before the mission flags them a spectator — so this, not
// IsAlive, is what stops a corpse being heard.
func TestCannotSpeakIsSilent(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, d := range []float64{0, 1, 5, 20} {
		p := speaker(d, 20)
		p.CanSpeak = new(bool) // false
		if g := directOf(self, p); g != 0 {
			t.Fatalf("silenced speaker at %.0fm: gain %v, want 0", d, g)
		}
	}
}

// TestCanSpeakDefaultsToTrue guards third-party integrations (and older builds
// of the Arma bridge) that do not report the field: omitting it must not
// silence every player they publish.
func TestCanSpeakDefaultsToTrue(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(5, 20)
	if p.CanSpeak != nil {
		t.Fatal("speaker() should leave CanSpeak unset")
	}
	if got, want := directOf(self, p), wantAtten(5, 20); math.Abs(got-want) > 1e-9 {
		t.Fatalf("speaker without canSpeak: gain %v, want %v", got, want)
	}
}

// TestSilencedSpectatorStaysSilent pins the ordering: the canSpeak gate has to
// be checked before the spectator rules, or a player killed while the listener
// is already a spectator would jump straight to full-volume spectator chat.
func TestSilencedSpectatorStaysSilent(t *testing.T) {
	spectator := Self{Pos: Vec3{0, 0, 0}, IsAlive: false}
	justKilled := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, CanSpeak: new(bool)}
	if g := directOf(spectator, justKilled); g != 0 {
		t.Fatalf("freshly killed player heard in spectator chat: gain %v, want 0", g)
	}
}

// TestVoiceVolumeScalesDirect pins the per-unit voice multiplier (TFAR's
// tf_voiceVolume, applied by its plugin as applyGain) onto the direct path.
func TestVoiceVolumeScalesDirect(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(5, 20)
	p.VoiceVolume = floatPtr(0.5)
	if got, want := directOf(self, p), wantAtten(5, 20)*0.5; math.Abs(got-want) > 1e-9 {
		t.Fatalf("voiceVolume 0.5 at 5m: gain %v, want %v", got, want)
	}
	// It applies to spectator chat too, which is otherwise a flat 1.
	quietSpectator := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, VoiceVolume: floatPtr(0.25)}
	if g := directOf(Self{IsAlive: false}, quietSpectator); math.Abs(g-0.25) > 1e-9 {
		t.Fatalf("spectator with voiceVolume 0.25: gain %v, want 0.25", g)
	}
}

// TestVoiceVolumeUnsetIsUnity: the field is optional, and a missing value must
// never mute a player. A negative one is nobody's intent and reads the same way.
func TestVoiceVolumeUnsetIsUnity(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, vv := range []*float64{nil, floatPtr(-1)} {
		p := speaker(5, 20)
		p.VoiceVolume = vv
		if got, want := directOf(self, p), wantAtten(5, 20); math.Abs(got-want) > 1e-9 {
			t.Fatalf("voiceVolume %v: gain %v, want %v (unity)", vv, got, want)
		}
	}
}

// TestVoiceVolumeZeroIsSilent is the distinction TestVoiceVolumeUnsetIsUnity
// exists to bound: 0 is the documented way to mute a unit's speech — TFAR's
// tf_voiceVolume is a public API variable and mods drive it — so it must not be
// folded in with "not supplied" the way RadioVolume folds its own zero in.
//
// The regression this pins: an ACE-unconscious player being heard by anyone
// standing over the body, because both the bridge and this package rounded a
// deliberate 0 up to unity.
func TestVoiceVolumeZeroIsSilent(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, d := range []float64{0, 1, 5, 20} {
		p := speaker(d, 20)
		p.VoiceVolume = floatPtr(0)
		if g := directOf(self, p); g != 0 {
			t.Fatalf("muted speaker at %.0fm: gain %v, want 0", d, g)
		}
	}
	// And in spectator chat, which bypasses the distance model entirely.
	muted := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, VoiceVolume: floatPtr(0)}
	if g := directOf(Self{IsAlive: false}, muted); g != 0 {
		t.Fatalf("muted spectator: gain %v, want 0", g)
	}
}

// TestVoiceVolumeIsDirectOnly pins the scope: upstream applies tf_voiceVolume in
// the direct-speech branch, so muting a unit's voice must not also silence the
// radio they are keying — ACE blocks the radio by its own means
// (tf_unable_to_use_radio), and a mission that mutes a unit's speech is not
// necessarily taking their radio away.
func TestVoiceVolumeIsDirectOnly(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	self.MonitoredFrequencies = []string{"50"}
	p := speaker(500, 20)
	p.VoiceVolume = floatPtr(0)
	p.TxFrequencies = []string{"50"}
	rc := Hear(self, p, []Radio{{ID: "r1", Kind: "sw", Frequency: "50", Range: 5000}},
		nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if rc.DirectGain != 0 {
		t.Fatalf("muted speaker's direct path: gain %v, want 0", rc.DirectGain)
	}
	if len(rc.Radios) == 0 {
		t.Fatal("muting a unit's voice must not take their radio path away")
	}
}

// TestHearingCapabilityDoesNotTouchTheReachModel is the point of keeping
// Self.HearingVolume out of Hear. Upstream applies globalVolume to the speaker's
// already-mixed buffer (plugin.cpp:731), downstream of both the audibility gate
// and the radio error levels, so being hard of hearing changes how loud people are
// and nothing else. Folding it in here would silently move both: someone at the
// edge of earshot would drop out entirely rather than getting quieter, and a marginal
// radio would garble differently.
func TestHearingCapabilityDoesNotTouchTheReachModel(t *testing.T) {
	p := speaker(19, 20, "50.0")
	radios := []Radio{{ID: "r0", Kind: "sw", Frequency: "50.0", Volume: 6, Range: 3000}}

	base := Hear(aliveSelf(Vec3{}, "50.0"), p, radios, nil, nil, nil,
		Intercom{}, Propagation{}, Spectator{})
	// Both halves have to be in play, or the comparisons below prove nothing.
	if base.DirectGain <= 0 || len(base.Radios) == 0 {
		t.Fatalf("baseline heard neither directly nor by radio: %+v", base)
	}

	for _, hv := range []float64{0, 0.05, 0.5, 1.5} {
		self := aliveSelf(Vec3{}, "50.0")
		self.HearingVolume = &hv
		got := Hear(self, p, radios, nil, nil, nil,
			Intercom{}, Propagation{}, Spectator{})
		if got.DirectGain != base.DirectGain {
			t.Errorf("hearing %v: direct gain %v, want %v unchanged",
				hv, got.DirectGain, base.DirectGain)
		}
		if len(got.Radios) != len(base.Radios) {
			t.Fatalf("hearing %v: %d radio paths, want %d",
				hv, len(got.Radios), len(base.Radios))
		}
		for i := range got.Radios {
			if got.Radios[i] != base.Radios[i] {
				t.Errorf("hearing %v: radio path %d = %+v, want %+v unchanged",
					hv, i, got.Radios[i], base.Radios[i])
			}
		}
	}
}

// TestHearingGainDefaultsToFullHearing pins the accessor. The zero value of the
// pointer means "the integration did not say", which has to read as normal hearing
// — reading it as 0 would silence everyone.
func TestHearingGainDefaultsToFullHearing(t *testing.T) {
	if got := (Self{}).HearingGain(); got != 1 {
		t.Errorf("absent hearing volume = %v, want 1", got)
	}
	for _, tc := range []struct{ in, want float64 }{
		{0, 0}, // total deafness is a real request, not "unset"
		{0.05, 0.05},
		{1, 1},
		{1.5, 1.5}, // not clamped, as upstream is not
		{-1, 1},    // nonsense; fall back rather than invert the signal
	} {
		in := tc.in
		if got := (Self{HearingVolume: &in}).HearingGain(); got != tc.want {
			t.Errorf("hearing volume %v = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// Two divers side by side hear each other as bubbles, not nothing: a living
// player who cannot speak and is under water is rendered at 5 m through a
// 100 Hz low-pass, as TFAR does. A corpse on land, which also reports
// canSpeak false, stays silent at once.
func TestUnderwaterSpeechIsMuffledNotMuted(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, -3})
	diver := Player{Nickname: "diver", Pos: Vec3{2, 0, -3}, IsAlive: true, CanSpeak: new(bool)}
	g, hz := directGain(self, diver, Propagation{})
	if g <= 0 || hz != cantSpeakLowPassHz {
		t.Fatalf("a diver 2 m away: gain %v low-pass %v, want muffled speech at 100 Hz", g, hz)
	}
	far := diver
	far.Pos = Vec3{40, 0, -3}
	if g, _ := directGain(self, far, Propagation{}); g != 0 {
		t.Fatalf("a diver 40 m away is heard at %v, want silence past 5 m", g)
	}
	corpse := Player{Nickname: "corpse", Pos: Vec3{2, 0, 0}, IsAlive: true, CanSpeak: new(bool)}
	if g, _ := directGain(self, corpse, Propagation{}); g != 0 {
		t.Fatalf("a silenced player on land is heard at %v, want 0", g)
	}
	dead := diver
	dead.IsAlive = false
	if g, _ := directGain(self, dead, Propagation{}); g != 0 {
		t.Fatalf("a dead diver is heard at %v, want 0", g)
	}
	rel := self
	rel.RelativePositions = true
	if g, _ := directGain(rel, diver, Propagation{}); g != 0 {
		t.Fatalf("with relative positions a silenced player is heard at %v, want 0", g)
	}
}

func TestUnderwaterLength(t *testing.T) {
	if got := underwaterLength(Vec3{0, 0, 1}, Vec3{10, 0, 1}); got != 0 {
		t.Errorf("both above: %v", got)
	}
	if got := underwaterLength(Vec3{0, 0, -1}, Vec3{10, 0, -1}); got != 10 {
		t.Errorf("both below: %v", got)
	}
	if got := underwaterLength(Vec3{0, 0, -2}, Vec3{0, 0, 2}); math.Abs(got-2) > 1e-9 {
		t.Errorf("half below: %v, want 2", got)
	}
	if got := distanceForDiverRadio(0); got != 300 {
		t.Errorf("calm water reach %v, want 300", got)
	}
	if got := distanceForDiverRadio(1); got != 70 {
		t.Errorf("storm reach %v, want 70", got)
	}
}
