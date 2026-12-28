package gamevoice

import (
	"math"
	"testing"
)

// rx builds a listener with the given monitored radios and computes how speaker
// p is heard, with no relayed transmit ranges (per-kind defaults apply).
func swRadio(freq string) Radio {
	return Radio{ID: freq, Kind: KindSW, Frequency: freq, Volume: 1, Stereo: "both"}
}

func TestHearRadioPathOnMatch(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	// Far beyond direct speech but within SW range: a single radio path, no
	// audible direct component.
	rc := Hear(self, speaker(500, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("want one radio path, got %+v", rc.Radios)
	}
	if rc.Radios[0].Frequency != "52.1" || rc.Radios[0].Kind != KindSW {
		t.Fatalf("unexpected radio path: %+v", rc.Radios[0])
	}
	if rc.DirectGain != 0 {
		t.Fatalf("speaker 500 m away should be inaudible directly, got %v", rc.DirectGain)
	}
}

func TestHearOffFrequencyNoPath(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	rc := Hear(self, speaker(100, 20, "99.9"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 0 {
		t.Fatalf("off-frequency must produce no radio path, got %+v", rc.Radios)
	}
}

func TestHearRangeCutoff(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	// Relay a tight 200 m transmit range; beyond it the radio path drops.
	ranges := map[string]float64{"52.1": 200}
	if rc := Hear(self, speaker(150, 20, "52.1"), radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 1 {
		t.Fatalf("within relayed range should be heard: %+v", rc.Radios)
	}
	if rc := Hear(self, speaker(250, 20, "52.1"), radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("beyond relayed range should be cut off: %+v", rc.Radios)
	}
}

// TestHearBothRadiosOnOneFrequency pins the model half of the reported bug: a
// listener carrying a short-wave and a long-range set both tuned to one net
// hears the transmission through both, each with its own identity so the caller
// can give each its own receive filter. TFAR does the same — isOverRadio returns
// one entry per matching radio, not one per frequency.
func TestHearBothRadiosOnOneFrequency(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "67")
	radios := []Radio{
		{ID: "sw:tf_anprc152#0", Kind: KindSW, Frequency: "67", Volume: 1, Stereo: "both"},
		{ID: "lr:tf_anprc155#0", Kind: KindLR, Frequency: "67", Volume: 1, Stereo: "left"},
	}
	rc := Hear(self, speaker(500, 20, "67"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 2 {
		t.Fatalf("want one path per radio, got %+v", rc.Radios)
	}
	if rc.Radios[0].ID == rc.Radios[1].ID {
		t.Fatalf("both paths carry id %q — nothing downstream could tell them apart", rc.Radios[0].ID)
	}
	// Each path takes its own radio's settings, not the first one's.
	if rc.Radios[0].Kind != KindSW || rc.Radios[1].Kind != KindLR {
		t.Fatalf("paths = %+v, want short-wave then long-range", rc.Radios)
	}
	if rc.Radios[1].Stereo != "left" {
		t.Fatalf("second path = %+v, want the long-range set's own ear", rc.Radios[1])
	}
}

// TestRadioPathCarriesRadioID pins that the id actually reaches the path. It is
// trivial and it is exactly the kind of field that gets added to a struct and
// forgotten in the append — where it fails silently, by degrading every path key
// back to the frequency.
func TestRadioPathCarriesRadioID(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{{ID: "sw:tf_anprc152#0", Kind: KindSW, Frequency: "52.1", Volume: 1}}
	rc := Hear(self, speaker(100, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("want one radio path, got %+v", rc.Radios)
	}
	if rc.Radios[0].ID != "sw:tf_anprc152#0" {
		t.Fatalf("path id = %q, want the listener's radio id", rc.Radios[0].ID)
	}
}

func TestHearMultipleFrequencies(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1", "40.0")
	radios := []Radio{swRadio("52.1"), swRadio("40.0")}
	p := speaker(100, 20, "52.1", "40.0")
	rc := Hear(self, p, radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 2 {
		t.Fatalf("want two radio paths for two matched frequencies, got %+v", rc.Radios)
	}
}

func TestHearDirectAndRadioCoexist(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	// Close enough to hear directly *and* keying a monitored radio: both paths.
	rc := Hear(self, speaker(8, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if rc.DirectGain <= 0 {
		t.Fatalf("nearby speaker should be audible directly, got %v", rc.DirectGain)
	}
	if len(rc.Radios) != 1 {
		t.Fatalf("and also on radio: %+v", rc.Radios)
	}
}

func TestHearErrorLevelRisesWithDistance(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 1000}
	near := Hear(self, speaker(100, 20, "52.1"), radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})
	far := Hear(self, speaker(900, 20, "52.1"), radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if !(far.Radios[0].ErrorLevel > near.Radios[0].ErrorLevel) {
		t.Fatalf("error level must rise with distance: near %v far %v",
			near.Radios[0].ErrorLevel, far.Radios[0].ErrorLevel)
	}
}

// tower builds a radio tower at distance x on the X axis — the same axis
// speaker() places remote players on, so the three positions are collinear and
// the loss arithmetic in these tests is by inspection.
func tower(x, rng float64) Antenna {
	return Antenna{Pos: Vec3{x, 0, 0}, Range: rng}
}

// TestAntennaLossSelectsLowestLoss drives the relay lookup directly. Both reach
// tests are one-sided: the speaker has to raise the tower with their *own* radio
// range, and the tower has to reach us with its own — which is what lets a 50 km
// mast serve a 3 km handheld, but only from close by.
func TestAntennaLossSelectsLowestLoss(t *testing.T) {
	from, to := Vec3{4000, 0, 0}, Vec3{0, 0, 0}
	const senderRange = 3000

	if _, ok := antennaLoss(from, to, nil, senderRange); ok {
		t.Fatal("no towers cannot relay anything")
	}
	// 4000 m from the speaker, well beyond their 3000 m radio: unreachable.
	if _, ok := antennaLoss(from, to, []Antenna{tower(0, 50000)}, senderRange); ok {
		t.Fatal("a tower the speaker cannot raise must not relay")
	}
	// Reachable by the speaker (1000 m), but its own 500 m does not carry to us.
	if _, ok := antennaLoss(from, to, []Antenna{tower(3000, 500)}, senderRange); ok {
		t.Fatal("a tower that cannot reach the listener must not relay")
	}
	if _, ok := antennaLoss(from, to, []Antenna{tower(3000, 0)}, senderRange); ok {
		t.Fatal("a tower with no range is inert")
	}
	if _, ok := antennaLoss(from, to, []Antenna{tower(3000, 5000)}, 0); ok {
		t.Fatal("an unknown sender range cannot reach any tower")
	}

	// Two qualifying towers: 3000 m out gives 1000/3000 + 3000/5000 = 0.9333,
	// 3500 m out gives 500/3000 + 3500/5000 = 0.8667. The lower wins.
	got, ok := antennaLoss(from, to, []Antenna{tower(3000, 5000), tower(3500, 5000)}, senderRange)
	if !ok {
		t.Fatal("expected a relay")
	}
	if want := 500.0/3000 + 3500.0/5000; math.Abs(got-want) > 1e-9 {
		t.Fatalf("loss = %v, want the lower of the two (%v)", got, want)
	}
}

// TestHearAntennaRelaysOutOfRange is the point of the feature: a transmission
// that the raw distance cuts off is carried by a tower in reach of both ends.
func TestHearAntennaRelaysOutOfRange(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 3000}
	p := speaker(4000, 20, "52.1") // 4 km away on a 3 km radio

	if rc := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("without towers this is out of range: %+v", rc.Radios)
	}
	rc := Hear(self, p, radios, ranges, []Antenna{tower(3000, 5000)}, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 {
		t.Fatalf("a tower in reach of both ends should relay it: %+v", rc.Radios)
	}
	if e := rc.Radios[0].ErrorLevel; e <= 0 || e > 1 {
		t.Fatalf("relayed error level %v out of (0,1]", e)
	}
}

// TestHearAntennaOutOfReachStaysCutOff pins that the relay is not a blanket
// range extension — each end has to reach the tower on its own terms.
func TestHearAntennaOutOfReachStaysCutOff(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 3000}
	p := speaker(4000, 20, "52.1")

	// Sitting on top of us, so its own range covers us — but 4 km from the
	// speaker, who cannot raise it.
	if rc := Hear(self, p, radios, ranges, []Antenna{tower(0, 50000)}, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("the speaker cannot raise this tower: %+v", rc.Radios)
	}
	// Close to the speaker, but too small to carry the last 3 km to us.
	if rc := Hear(self, p, radios, ranges, []Antenna{tower(3000, 500)}, nil, Intercom{}, Propagation{}, Spectator{}); len(rc.Radios) != 0 {
		t.Fatalf("this tower cannot reach the listener: %+v", rc.Radios)
	}
}

// TestHearAntennaImprovesInRangeSignal covers the other half of TFAR's
// min(antenna loss, distance ratio): a tower also cleans up a signal that was
// already getting through, badly.
func TestHearAntennaImprovesInRangeSignal(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	ranges := map[string]float64{"52.1": 3000}
	p := speaker(2900, 20, "52.1") // ratio 0.967 — barely intelligible

	plain := Hear(self, p, radios, ranges, nil, nil, Intercom{}, Propagation{}, Spectator{})
	// Halfway between us, with range to spare: 1400/3000 + 1500/20000 = 0.542.
	relayed := Hear(self, p, radios, ranges, []Antenna{tower(1500, 20000)}, nil, Intercom{}, Propagation{}, Spectator{})
	if len(plain.Radios) != 1 || len(relayed.Radios) != 1 {
		t.Fatalf("both should be heard: %+v / %+v", plain.Radios, relayed.Radios)
	}
	if !(relayed.Radios[0].ErrorLevel < plain.Radios[0].ErrorLevel) {
		t.Fatalf("a well-placed tower should clean up a marginal signal: "+
			"relayed %v, direct %v", relayed.Radios[0].ErrorLevel, plain.Radios[0].ErrorLevel)
	}
}

func TestCalcErrorLevelMonotonic(t *testing.T) {
	prev := -1.0
	// 2.0 is the ceiling on antenna loss (both reach tests are strict, so each
	// of the two terms is below 1), and the error level must stay inside [0,1]
	// there: the radio effect reads it as a proportion.
	for _, r := range []float64{0, 0.1, 0.25, 0.5, 0.9, 1.0, 1.5, 2.0} {
		e := calcErrorLevel(r)
		if e < prev {
			t.Fatalf("calcErrorLevel not monotonic at ratio %v: %v < %v", r, e, prev)
		}
		if e < 0 || e > 1 {
			t.Fatalf("calcErrorLevel out of [0,1] at ratio %v: %v", r, e)
		}
		prev = e
	}
}

// Half duplex: the set being keyed does not receive while it is keyed, so a
// transmission on that net is heard on the listener's other radios only.
// Full duplex, or an integration that says nothing, keeps every set receiving.
func TestKeyedRadioDoesNotReceiveUnlessFullDuplex(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{
		{ID: "sw:1", Kind: KindSW, Frequency: "52.1", Volume: 1, Class: "tf_anprc152", PTT: true},
		{ID: "lr:1", Kind: KindLR, Frequency: "52.1", Volume: 1, Class: "tf_rt1523g"},
	}
	hear := func(fd *bool) []RadioPath {
		s := self
		s.FullDuplex = fd
		return Hear(s, speaker(500, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{}).Radios
	}
	if got := hear(boolp(false)); len(got) != 1 || got[0].ID != "lr:1" {
		t.Fatalf("half duplex: %+v, want the long-range set alone", got)
	}
	if got := hear(boolp(true)); len(got) != 2 {
		t.Fatalf("full duplex: %+v, want both sets", got)
	}
	if got := hear(nil); len(got) != 2 {
		t.Fatalf("unset: %+v, want both sets, as before the field existed", got)
	}
}

// Upstream compares the classname, so a player carrying two identical sets
// on one net mutes both while keying either. Reproduced, not improved on.
func TestKeyingOneOfTwoIdenticalRadiosMutesBoth(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	self.FullDuplex = boolp(false)
	radios := []Radio{
		{ID: "a", Kind: KindSW, Frequency: "52.1", Volume: 1, Class: "tf_anprc152", PTT: true},
		{ID: "b", Kind: KindSW, Frequency: "52.1", Volume: 1, Class: "tf_anprc152"},
	}
	if got := Hear(self, speaker(500, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{}).Radios; len(got) != 0 {
		t.Fatalf("two identical keyed-class sets: %+v, want neither receiving", got)
	}
	// Without a classname the id is the model, so only the keyed set is mute.
	for i := range radios {
		radios[i].Class = ""
	}
	if got := Hear(self, speaker(500, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{}).Radios; len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("no classnames: %+v, want the unkeyed set alone", got)
	}
}

// A submerged listener is off the net: a set they cannot use receives
// nothing, as isOverRadio gates its rungs on canUseSWRadio / canUseLRRadio.
// An integration that sends no usability keeps every set receiving.
func TestSubmergedListenerIsOffTheNet(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1", "40.0")
	radios := []Radio{
		{ID: "sw", Kind: KindSW, Frequency: "52.1", Volume: 1},
		{ID: "lr", Kind: KindLR, Frequency: "40.0", Volume: 1},
	}
	sw := speaker(100, 20, "52.1")
	lr := speaker(100, 20, "40.0")
	hear := func(s Self, p Player) int {
		return len(Hear(s, p, radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{}).Radios)
	}
	if hear(self, sw) != 1 || hear(self, lr) != 1 {
		t.Fatal("with no usability sent, a set did not receive")
	}
	self.CanUseShortWave, self.CanUseLongRange, self.CanUseDiver = boolp(false), boolp(false), boolp(true)
	if hear(self, sw) != 0 || hear(self, lr) != 0 {
		t.Fatal("a listener who cannot use their sets still received")
	}
	// A diver transmission reaches a submerged listener's short-wave set,
	// and is heard through the diver band.
	sw.TxKinds = map[string]string{"52.1": KindDD}
	rc := Hear(self, sw, radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 || rc.Radios[0].Kind != KindDD {
		t.Fatalf("a diver transmission to a submerged listener: %+v, want one diver-band path", rc.Radios)
	}
}

// Under water a radio hop is charged range/distanceForDiverRadio per metre:
// at default sea state a 3 km short-wave set reaches 300 m through water.
func TestUnderwaterMetresCostMore(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, -5}, "52.1")
	radios := []Radio{{ID: "sw", Kind: KindSW, Frequency: "52.1", Volume: 1}}
	at := func(d float64, waves float64) int {
		p := speaker(d, 20, "52.1")
		p.Pos[2] = -5
		return len(Hear(self, p, radios, nil, nil, nil, Intercom{}, Propagation{WavesLevel: waves}, Spectator{}).Radios)
	}
	if at(250, 0) != 1 {
		t.Fatal("250 m through calm water is within a short-wave set's 300 m")
	}
	if at(350, 0) != 0 {
		t.Fatal("350 m through calm water reached, want cut off at 300 m")
	}
	if at(100, 1) != 0 {
		t.Fatal("100 m through a storm reached, want cut off at 70 m")
	}
	surface := aliveSelf(Vec3{0, 0, 0}, "52.1")
	if len(Hear(surface, speaker(2500, 20, "52.1"), radios, nil, nil, nil, Intercom{}, Propagation{}, Spectator{}).Radios) != 1 {
		t.Fatal("the surface range changed")
	}
}
