package gamevoice

import (
	"math"
	"testing"
)

// --- Terrain interference ---

// TestEffectiveRadioDistanceMatchesTFAR pins clientData::effectiveDistanceTo
// (ts/src/clientData.cpp:125) against values computed independently here, so the
// test fails if the formula drifts rather than only if the code stops compiling.
func TestEffectiveRadioDistanceMatchesTFAR(t *testing.T) {
	ref := func(d, tI, coef, mult float64) float64 {
		return (d + tI*coef + tI*coef*(d/2000)) * mult
	}
	for _, tc := range []struct{ d, tI, coef, mult float64 }{
		{1000, 0, 7, 1},     // clear line of sight: unchanged
		{1000, 100, 7, 1},   // a hill needing 100 m of clearance
		{250, 100, 7, 1},    // same hill, short link: the scaling term is small
		{4000, 100, 7, 1},   // same hill, long link: the scaling term dominates
		{1000, 100, 9.5, 1}, // a mission that raised the coefficient
		{1000, 100, 7, 1.5}, // and one that shortened every radio
	} {
		want := ref(tc.d, tc.tI, tc.coef, tc.mult)
		got := effectiveRadioDistance(tc.d, tc.tI, Propagation{
			TerrainCoefficient: tc.coef, ReceivingDistanceMult: tc.mult,
		})
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("effectiveRadioDistance(d=%v tI=%v coef=%v mult=%v) = %v, want %v",
				tc.d, tc.tI, tc.coef, tc.mult, got, want)
		}
	}
}

// TestEffectiveRadioDistanceIsClearWithoutTerrain pins the no-op case, which is
// the one that runs for almost every player almost all the time: with no terrain
// in the way the coefficients multiply zero and the raw distance survives.
func TestEffectiveRadioDistanceIsClearWithoutTerrain(t *testing.T) {
	if got := effectiveRadioDistance(1234, 0, Propagation{}); got != 1234 {
		t.Fatalf("clear line of sight = %v, want the raw 1234", got)
	}
}

// TestPropagationZeroValueIsTFARDefaults pins that an integration which does not
// model terrain — or omits the block — gets stock TFAR behaviour.
func TestPropagationZeroValueIsTFARDefaults(t *testing.T) {
	pr := Propagation{}.resolve()
	if pr.TerrainCoefficient != defaultTerrainCoefficient {
		t.Errorf("coefficient = %v, want %v", pr.TerrainCoefficient, defaultTerrainCoefficient)
	}
	if pr.ReceivingDistanceMult != defaultReceivingDistanceMult {
		t.Errorf("mult = %v, want %v", pr.ReceivingDistanceMult, defaultReceivingDistanceMult)
	}
	if pr.SpeakRangeScale != defaultSpeakRangeScale {
		t.Errorf("speak range scale = %v, want %v", pr.SpeakRangeScale, defaultSpeakRangeScale)
	}
	if pr.DirectLevelTrim != defaultDirectLevelTrim {
		t.Errorf("direct level trim = %v, want %v", pr.DirectLevelTrim, defaultDirectLevelTrim)
	}
	if (State{}).PropagationOrDefault() != pr {
		t.Error("an omitted propagation block must resolve the same way")
	}
}

// --- Server voice policy ---

// TestSpeakRangeScaleMovesEveryVoiceMode pins the knob an event operator actually
// reaches for. It multiplies the range before both the falloff and the gate, so
// the three modes keep their proportions to each other and the cutoff tracks.
func TestSpeakRangeScaleMovesEveryVoiceMode(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, tc := range []struct {
		scale  float64
		rng    float64
		cutoff float64 // 1.25 x scaled range
	}{
		{0.5, 20, 12.5},
		{0.5, 5, 3.125},
		{0.5, 60, 37.5},
		{2, 20, 50},
	} {
		pr := Propagation{SpeakRangeScale: tc.scale}
		if g := directOfPr(self, speaker(tc.cutoff*0.98, tc.rng), pr); g <= 0 {
			t.Errorf("scale %v, range %v: silent just inside %.3fm, want audible",
				tc.scale, tc.rng, tc.cutoff)
		}
		if g := directOfPr(self, speaker(tc.cutoff*1.02, tc.rng), pr); g != 0 {
			t.Errorf("scale %v, range %v: gain %v just past %.3fm, want silence",
				tc.scale, tc.rng, tc.cutoff, g)
		}
	}
}

// TestSpeakRangeScaleIsMonotonic pins the sign, because a scale that quietly
// worked the wrong way round would still pass a cutoff test at one value.
func TestSpeakRangeScaleIsMonotonic(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(15, 20)
	tighter := directOfPr(self, p, Propagation{SpeakRangeScale: 0.75})
	stock := directOfPr(self, p, Propagation{})
	wider := directOfPr(self, p, Propagation{SpeakRangeScale: 1.5})
	if !(tighter < stock && stock < wider) {
		t.Fatalf("at 15m: scale 0.75 %v, stock %v, scale 1.5 %v — want increasing",
			tighter, stock, wider)
	}
}

// TestDirectLevelTrimIsFlat pins that the trim only moves the level. It exists to
// reconcile our rendering against X3DAudio's stereo matrix, which is a gain
// difference and not a range one — so it must not shift where a speaker cuts out.
func TestDirectLevelTrimIsFlat(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	pr := Propagation{DirectLevelTrim: 0.5}
	for _, d := range []float64{2, 5, 10, 20, 24} {
		stock := directOfPr(self, speaker(d, 20), Propagation{})
		trimmed := directOfPr(self, speaker(d, 20), pr)
		if math.Abs(trimmed-stock*0.5) > 1e-12 {
			t.Errorf("at %.0fm: trimmed %v, want half of %v", d, trimmed, stock)
		}
	}
	// The cutoff is where it was.
	if g := directOfPr(self, speaker(24, 20), pr); g <= 0 {
		t.Error("trim moved the cutoff inwards")
	}
	if g := directOfPr(self, speaker(26, 20), pr); g != 0 {
		t.Errorf("trim moved the cutoff outwards: gain %v at 26m", g)
	}
}

// TestDirectLevelTrimSparesSpectators pins the exemption. Two spectators share a
// comms channel rather than a position — upstream reaches them through
// isHearableInPureSpectator, which bypasses the direct-speech block and its
// X3DAudio rendering entirely (plugin.cpp:514, :592). There is no level offset
// there to correct, so trimming them would just make the spectator room quiet.
func TestDirectLevelTrimSparesSpectators(t *testing.T) {
	dead := Self{Pos: Vec3{0, 0, 0}, IsAlive: false}
	other := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false, SpeakDistance: 20}
	if g := directOfPr(dead, other, Propagation{DirectLevelTrim: 0.25}); g != 1 {
		t.Fatalf("spectator to spectator under a trim: gain %v, want 1", g)
	}
	// A spectator listening to a *living* player is on the in-world path and is
	// trimmed like anyone else.
	living := speaker(10, 20)
	stock := directOfPr(dead, living, Propagation{})
	if g := directOfPr(dead, living, Propagation{DirectLevelTrim: 0.25}); math.Abs(g-stock*0.25) > 1e-12 {
		t.Fatalf("spectator hearing the living: gain %v, want a quarter of %v", g, stock)
	}
}

// TestVoicePolicyRejectsNonPositiveValues pins the fallback. A server that omits
// the [voice] section, or writes a zero into it, must get stock TFAR ranges
// rather than a silent world.
func TestVoicePolicyRejectsNonPositiveValues(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	stock := directOfPr(self, speaker(10, 20), Propagation{})
	for _, v := range []float64{0, -1} {
		pr := Propagation{SpeakRangeScale: v, DirectLevelTrim: v}
		if g := directOfPr(self, speaker(10, 20), pr); g != stock {
			t.Errorf("policy %v: gain %v, want the stock %v", v, g, stock)
		}
	}
}

// TestTerrainBreaksAnInRangeLink is the headline behaviour: a link that is
// comfortably inside the radio's raw range goes dead once a hill stands in it.
// TFAR gates the cutoff on the effective distance, not the raw one
// (clientData.cpp:198).
func TestTerrainBreaksAnInRangeLink(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 1000}

	p := speaker(900, 20, "52.1")
	if rc := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 1 {
		t.Fatalf("900 m on a 1000 m radio should be heard, got %+v", rc.Radios)
	}
	// 100 m of terrain costs 700 m flat plus 700*(900/2000) = 315 m — well past
	// the radio's reach.
	p.TerrainInterception = 100
	if rc := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("a hill in the way should break the link, got %+v", rc.Radios)
	}
}

// TestTerrainRaisesTheErrorLevel pins the other half: terrain short of breaking
// a link still degrades it, because the same effective distance feeds the error
// curve (plugin.cpp:610).
func TestTerrainRaisesTheErrorLevel(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 5000}

	p := speaker(1000, 20, "52.1")
	clear := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})
	p.TerrainInterception = 50
	hill := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})

	if len(clear.Radios) != 1 || len(hill.Radios) != 1 {
		t.Fatalf("both should still be in range: %+v / %+v", clear.Radios, hill.Radios)
	}
	if hill.Radios[0].ErrorLevel <= clear.Radios[0].ErrorLevel {
		t.Fatalf("terrain should degrade the signal: clear %v, hill %v",
			clear.Radios[0].ErrorLevel, hill.Radios[0].ErrorLevel)
	}
}

// TestTerrainDoesNotBlockAnAntenna pins the divergence that is *not* a
// divergence: AntennaManager::findConnection takes raw Position3Ds, so a tower is
// reachable on line of sight no matter what stands between the two players. A
// hill that breaks the direct link must still be rescued by a tower in reach.
func TestTerrainDoesNotBlockAnAntenna(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 1000}
	p := speaker(900, 20, "52.1")
	p.TerrainInterception = 100

	if rc := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("precondition: the hill should break the unrelayed link, got %+v", rc.Radios)
	}
	rc := Hear(self, p, radios, ranges, []Antenna{tower(450, 5000)}, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("a tower in reach of both ends should carry it regardless of terrain, got %+v", rc.Radios)
	}
}

// TestTerrainAppliesToSpeakerRadios pins the decision recorded in speakerPaths:
// the terrain sample is listener-to-sender while the hop is sender-to-radio, and
// we apply it anyway, because upstream's speaker range check is a plain
// effectiveDistanceTo(sender) — terrain and all (clientData.cpp:315).
func TestTerrainAppliesToSpeakerRadios(t *testing.T) {
	self := aliveSelf(Vec3{5, 0, 0})
	speakers := []SpeakerRadio{speakerAt(10, 20, "52.1")}
	ranges := map[string]float64{"52.1": 1000}

	p := speaker(900, 20, "52.1")
	if rc := Hear(self, p, nil, ranges, nil, speakers, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) != 1 {
		t.Fatalf("precondition: the loudspeaker should receive it, got %+v", rc.Speakers)
	}
	p.TerrainInterception = 100
	if rc := Hear(self, p, nil, ranges, nil, speakers, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) != 0 {
		t.Fatalf("terrain should stop the loudspeaker receiving too, got %+v", rc.Speakers)
	}
}

// --- Object / LOS occlusion ---

// TestObjectsShortenDirectSpeech pins plugin.cpp:541 — "2m more dist for each
// obstacle". This is the whole level effect obstacles have; the filter itself
// runs at unity gain.
func TestObjectsShortenDirectSpeech(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(10, 20)

	clear := directOf(self, p)
	p.ObjectInterception = 3
	walled := directOf(self, p)

	// Three obstacles read as 6 m further away.
	want := wantAtten(16, 20)
	if math.Abs(walled-want) > 1e-9 {
		t.Fatalf("3 obstacles at 10 m = %v, want the 16 m gain %v", walled, want)
	}
	if walled >= clear {
		t.Fatalf("obstacles must not make a speaker louder: clear %v, walled %v", clear, walled)
	}
}

// TestObjectPenaltyIsNotClamped pins a deliberate asymmetry in upstream: the
// obstacle count is clamped to five for the *filter* only, so a deep stack of
// walls keeps costing range after it has stopped getting any duller.
func TestObjectPenaltyIsNotClamped(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(10, 60)
	p.ObjectInterception = 5
	five := directOf(self, p)
	p.ObjectInterception = 9
	nine := directOf(self, p)
	if nine >= five {
		t.Fatalf("past the filter's clamp the distance penalty must keep growing: 5 -> %v, 9 -> %v", five, nine)
	}
}

// TestObjectsDoNotAffectRadio pins the split: obstacles obstruct direct speech
// only. TFAR adds them to distanceFromClient, which the radio path never reads.
func TestObjectsDoNotAffectRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 1000}

	p := speaker(500, 20, "52.1")
	clear := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})
	p.ObjectInterception = 5
	walled := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})

	if len(clear.Radios) != 1 || len(walled.Radios) != 1 {
		t.Fatalf("both should be in range: %+v / %+v", clear.Radios, walled.Radios)
	}
	if clear.Radios[0].ErrorLevel != walled.Radios[0].ErrorLevel {
		t.Fatalf("obstacles must not touch the radio path: %v vs %v",
			clear.Radios[0].ErrorLevel, walled.Radios[0].ErrorLevel)
	}
}

// TestTerrainDoesNotAffectDirectSpeech is the mirror image, and together with the
// test above pins the disjointness the addon relies on: TFAR measures terrain
// only for far players and obstacles only for near ones
// (fnc_preparePositionCoordinates.sqf), so neither model may leak into the other.
func TestTerrainDoesNotAffectDirectSpeech(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(10, 20)
	clear := directOf(self, p)
	p.TerrainInterception = 250
	if hill := directOf(self, p); hill != clear {
		t.Fatalf("terrain must not touch direct speech: %v vs %v", clear, hill)
	}
}

// --- Direct-speech reach (helpers.cpp:112-143, plugin.cpp:546) ---

// TestVoiceModesCutWhereTFARCuts pins the three stock voice modes against the
// distance TFAR actually silences them at.
//
// It has been wrong twice, in opposite directions, so it is worth being explicit
// about where the number comes from. TFAR's 5/20/60 are curve parameters, not
// cutoffs. The analytic falloff runs to 2x the range; the `voiceVolume + 15` gate
// (plugin.cpp:546) cuts that to min(range+15, 2*range) = 10/35/75. But neither is
// what a player hears, because the scalar attenuation is commented out on the
// on-foot path (plugin.cpp:554-557) and the level comes entirely from the 25-point
// curve handed to X3DAudio, which terminates at {1.25, 0} (helpers.cpp:138).
// Reach is 1.25x the range, and the gate never binds first at stock ranges.
//
// Yelling lands on 75 m either way — 1.25 x 60 and 60 + 15 coincide — which is
// exactly why the previous version of this test passed while whisper and normal
// carried 60% and 40% too far.
func TestVoiceModesCutWhereTFARCuts(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, tc := range []struct {
		mode  string
		rng   float64
		reach float64
	}{
		{"whisper", 5, 6.25}, // was 10 — the analytic curve's floor
		{"normal", 20, 25},   // was 35 — the gate
		{"yelling", 60, 75},  // unchanged: 1.25x and the gate agree here
	} {
		if g := directOf(self, speaker(tc.reach-1, tc.rng)); g <= 0 {
			t.Errorf("%s at %.2fm (just inside %.2fm): silent, want audible",
				tc.mode, tc.reach-1, tc.reach)
		}
		if g := directOf(self, speaker(tc.reach+1, tc.rng)); g != 0 {
			t.Errorf("%s at %.2fm (just past %.2fm): gain %v, want silence",
				tc.mode, tc.reach+1, tc.reach, g)
		}
	}
}

// TestTheAudibilityGateStillBinds keeps the `voiceVolume + 15` gate honest. At
// stock ranges the curve's 1.25x cutoff always comes first, so the gate is
// unobservable and easy to delete as dead code — but it is real upstream, and it
// binds as soon as a range is long enough that 15 m is less than a quarter of it
// (i.e. past 60 m). A server scaling ranges up gets there immediately.
func TestTheAudibilityGateStillBinds(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	// Scale a normal speaker to 80 m: the gate sits at 95 m, the curve at 100.
	pr := Propagation{SpeakRangeScale: 4}
	if g := directOfPr(self, speaker(94, 20), pr); g <= 0 {
		t.Error("80 m range at 94 m: silent, want audible (inside the 95 m gate)")
	}
	if g := directOfPr(self, speaker(96, 20), pr); g != 0 {
		t.Errorf("80 m range at 96 m: gain %v, want silence — the gate did not bind "+
			"(the curve alone would carry to 100 m)", g)
	}
}

// TestYellingDoesNotCarryToTwiceItsRange is the same finding stated as the
// symptom it produced: a yelling player audible at 100 m, at about -50 dB.
func TestYellingDoesNotCarryToTwiceItsRange(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	for _, d := range []float64{80, 100, 119} {
		if g := directOf(self, speaker(d, 60)); g != 0 {
			t.Errorf("yelling heard at %.0fm (gain %v) — TFAR cuts at 75 m", d, g)
		}
	}
}

// TestWhisperIsGovernedByTheCurveNotTheGate pins that the gate is a second
// limit rather than a replacement: a whisper is silent at 6.25 m, nowhere near
// the gate's 20 m, so the gate must not extend anything.
func TestWhisperIsGovernedByTheCurveNotTheGate(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	if g := directOf(self, speaker(12, 5)); g != 0 {
		t.Fatalf("whisper at 12 m: gain %v — the curve should already be silent", g)
	}
}

// TestObstaclesPushASpeakerOutOfRange pins that the cutoff reads the
// obstacle-inflated distance, as TFAR's distanceFromClient does (plugin.cpp:541):
// walls can take a speaker who is comfortably in range and put them out of it.
func TestObstaclesPushASpeakerOutOfRange(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(20, 20) // inside the 25 m cutoff
	if directOf(self, p) <= 0 {
		t.Fatal("precondition: 20 m should be audible for a normal speaker")
	}
	p.ObjectInterception = 3 // +6 m -> 26 m, past it
	if g := directOf(self, p); g != 0 {
		t.Fatalf("3 obstacles at 20 m = 26 m effective: gain %v, want silence", g)
	}
}

// TestSpectatorsBypassTheGate pins the one case that must ignore distance
// entirely. Upstream skips the whole direct-speech branch — gate included — when
// both parties are spectating, letting the audio through unattenuated.
func TestSpectatorsBypassTheGate(t *testing.T) {
	dead := Self{Pos: Vec3{0, 0, 0}, IsAlive: false}
	other := Player{Pos: Vec3{5000, 0, 0}, IsAlive: false}
	if g := directOf(dead, other); g != 1 {
		t.Fatalf("two spectators 5 km apart: gain %v, want 1", g)
	}
}
