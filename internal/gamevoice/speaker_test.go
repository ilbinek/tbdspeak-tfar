package gamevoice

import (
	"slices"
	"testing"
)

// speakerAt builds a radio in speaker mode at distance x on the X axis — the
// same axis speaker() places talkers on, so the geometry in these tests reads
// by inspection.
func speakerAt(x, rng float64, freqs ...string) SpeakerRadio {
	return SpeakerRadio{ID: "sp1", Pos: Vec3{x, 0, 0}, Frequencies: freqs, Range: rng}
}

// TestSpeakerHeardWithoutOwnRadio is the headline behaviour of speaker mode: a
// radio playing out loud is heard by whoever is standing near it, whether or
// not they carry a radio themselves.
func TestSpeakerHeardWithoutOwnRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}) // no monitored frequencies, no radios at all
	p := speaker(100, 20, "52.1")
	speakers := []SpeakerRadio{speakerAt(10, 20, "52.1")}

	rc := Hear(self, p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("a radio on speaker should be heard with no radio of our own: %+v", rc.Speakers)
	}
	if len(rc.Radios) != 0 {
		t.Fatalf("but it is not an in-head radio path: %+v", rc.Radios)
	}
	if rc.Speakers[0].Frequency != "52.1" || rc.Speakers[0].Pos != (Vec3{10, 0, 0}) {
		t.Fatalf("unexpected speaker path: %+v", rc.Speakers[0])
	}
}

func TestSpeakerIgnoresOffFrequency(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(100, 20, "99.9")
	rc := Hear(self, p, nil, nil, nil, []SpeakerRadio{speakerAt(10, 20, "52.1")}, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 0 {
		t.Fatalf("a speaker tuned elsewhere stays silent: %+v", rc.Speakers)
	}
}

// TestSpeakerFalloffMeasuredFromTheRadio pins that the acoustic hop is
// listener↔radio, not listener↔talker: walking away from the radio quietens it
// even though the talker has not moved.
func TestSpeakerFalloffMeasuredFromTheRadio(t *testing.T) {
	p := speaker(1000, 20, "52.1")
	speakers := []SpeakerRadio{speakerAt(0, 20, "52.1")} // the radio is at the origin

	near := Hear(aliveSelf(Vec3{5, 0, 0}), p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	far := Hear(aliveSelf(Vec3{35, 0, 0}), p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(near.Speakers) != 1 {
		t.Fatalf("standing next to the radio should be audible: %+v", near.Speakers)
	}
	if !(near.Speakers[0].Gain > far.Speakers[0].Gain) {
		t.Fatalf("gain must fall off with distance from the radio: near %v far %v",
			near.Speakers[0].Gain, far.Speakers[0].Gain)
	}
	// Well beyond the audible radius there is no path at all.
	out := Hear(aliveSelf(Vec3{500, 0, 0}), p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(out.Speakers) != 0 {
		t.Fatalf("out of earshot of the radio should be silent: %+v", out.Speakers)
	}
}

// TestSpeakerErrorLevelIndependentOfListener is the observable consequence of
// measuring the radio hop talker↔radio rather than talker↔listener: how well
// the radio is receiving cannot depend on where the listener stands.
func TestSpeakerErrorLevelIndependentOfListener(t *testing.T) {
	p := speaker(1000, 20, "52.1")
	speakers := []SpeakerRadio{speakerAt(0, 40, "52.1")}
	ranges := map[string]float64{"52.1": 3000}

	a := Hear(aliveSelf(Vec3{5, 0, 0}), p, nil, ranges, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	b := Hear(aliveSelf(Vec3{0, 30, 0}), p, nil, ranges, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(a.Speakers) != 1 || len(b.Speakers) != 1 {
		t.Fatalf("both listeners should hear it: %+v / %+v", a.Speakers, b.Speakers)
	}
	if a.Speakers[0].ErrorLevel != b.Speakers[0].ErrorLevel {
		t.Fatalf("error level moved with the listener: %v vs %v",
			a.Speakers[0].ErrorLevel, b.Speakers[0].ErrorLevel)
	}
}

// TestSpeakerRangeGateIsSenderToRadio pins the other half of that choice: the
// radio has to be able to receive the transmission, however close the listener
// is standing to it.
func TestSpeakerRangeGateIsSenderToRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(4000, 20, "52.1") // 4 km away on a 3 km radio
	ranges := map[string]float64{"52.1": 3000}
	speakers := []SpeakerRadio{speakerAt(0, 20, "52.1")}

	if rc := Hear(self, p, nil, ranges, nil, speakers, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) != 0 {
		t.Fatalf("the radio cannot receive this transmission: %+v", rc.Speakers)
	}
	// A tower bridging talker → radio puts it back on the air.
	rc := Hear(self, p, nil, ranges, []Antenna{tower(3000, 5000)}, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("a relay to the radio should restore it: %+v", rc.Speakers)
	}
}

// TestSpeakerAndOwnRadioCoexist: hearing it out loud does not replace hearing it
// in your earpiece, and the two are separate paths.
func TestSpeakerAndOwnRadioCoexist(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	radios := []Radio{swRadio("52.1")}
	rc := Hear(self, speaker(100, 20, "52.1"), radios, nil, nil,
		[]SpeakerRadio{speakerAt(10, 20, "52.1")}, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Radios) != 1 || len(rc.Speakers) != 1 {
		t.Fatalf("want one of each path, got radios %+v speakers %+v", rc.Radios, rc.Speakers)
	}
}

// TestSpeakerMultiFrequencyYieldsOnePath: a radio tuned to several of the
// talker's frequencies is still one loudspeaker. Emitting a path per frequency
// would sum identical copies of the same audio.
func TestSpeakerMultiFrequencyYieldsOnePath(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(100, 20, "52.1", "40.0")
	rc := Hear(self, p, nil, nil, nil, []SpeakerRadio{speakerAt(10, 20, "52.1", "40.0")}, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("one radio is one path, got %+v", rc.Speakers)
	}
}

// TestSpeakerPathsCapped bounds the work: each path is a live filter, delay line
// and ramp, and past a handful the extra copies are inaudible anyway.
func TestSpeakerPathsCapped(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(100, 20, "52.1")
	var speakers []SpeakerRadio
	for i := 0; i < 10; i++ {
		speakers = append(speakers, SpeakerRadio{
			ID: string(rune('a' + i)), Pos: Vec3{float64(i), 0, 0},
			Frequencies: []string{"52.1"}, Range: 50,
		})
	}
	rc := Hear(self, p, nil, nil, nil, speakers, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != maxSpeakerPaths {
		t.Fatalf("want %d paths, got %d", maxSpeakerPaths, len(rc.Speakers))
	}
	// The loudest survive, so the nearest radios are the ones kept.
	for i := 1; i < len(rc.Speakers); i++ {
		if rc.Speakers[i].Gain > rc.Speakers[i-1].Gain {
			t.Fatalf("kept paths should be the loudest, got %+v", rc.Speakers)
		}
	}
}

// TestSpectatorHearsSpeakerRadio and its sibling pin a deliberate asymmetry: a
// radio playing out loud is a world sound, so it reaches a spectator exactly as
// in-world speech already does — but the dead still get no in-head radio.
func TestSpectatorHearsSpeakerRadio(t *testing.T) {
	dead := Self{Pos: Vec3{0, 0, 0}, IsAlive: false, MonitoredFrequencies: []string{"52.1"}}
	rc := Hear(dead, speaker(100, 20, "52.1"), []Radio{swRadio("52.1")}, nil, nil,
		[]SpeakerRadio{speakerAt(10, 20, "52.1")}, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("a spectator should hear a loudspeaker: %+v", rc.Speakers)
	}
	if len(rc.Radios) != 0 {
		t.Fatalf("but not their own radio: %+v", rc.Radios)
	}
}

func TestSpeakerSilentWhenNobodyTransmitting(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	quiet := speaker(100, 20) // keying nothing
	if rc := Hear(self, quiet, nil, nil, nil, []SpeakerRadio{speakerAt(10, 20, "52.1")}, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) != 0 {
		t.Fatalf("nothing transmitted, nothing to play: %+v", rc.Speakers)
	}
	dead := Player{Pos: Vec3{100, 0, 0}, IsAlive: false, TxFrequencies: []string{"52.1"}}
	if rc := Hear(self, dead, nil, nil, nil, []SpeakerRadio{speakerAt(10, 20, "52.1")}, Intercom{}, Propagation{}, Spectator{}); len(rc.Speakers) != 0 {
		t.Fatalf("the dead do not transmit: %+v", rc.Speakers)
	}
}

func TestSpeakerWithoutRangeIsInert(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	rc := Hear(self, speaker(100, 20, "52.1"), nil, nil, nil,
		[]SpeakerRadio{speakerAt(10, 0, "52.1")}, Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 0 {
		t.Fatalf("a speaker with no audible range is inert: %+v", rc.Speakers)
	}
}

// carriedBy is a radio in speaker mode carried by a player, as the Arma bridge
// reports it: the owner is the player's in-game name, the kind says which of
// their radios it is, and its position is wherever that player is standing.
func carriedBy(owner, kind string, x, rng float64, freqs ...string) SpeakerRadio {
	return SpeakerRadio{ID: "sp:" + owner + ":" + kind, Owner: owner, Kind: kind,
		Pos: Vec3{x, 0, 0}, Frequencies: freqs, Range: rng}
}

// keying is a talker with a name, keying one frequency on a radio of the given
// kind — the pair the half-duplex rule is judged on.
func keying(d float64, nick, kind, freq string) Player {
	p := speaker(d, 20, freq)
	p.Nickname = nick
	p.TxKinds = map[string]string{freq: kind}
	return p
}

// TestSpeakerHalfDuplexIsPerRadio is the rule this is all built on: only the one
// set the talker is keying stays silent. Their *other* radios are genuinely
// receiving the transmission and play it out loud — the reported case of a
// long-range set on your back while you key the short-wave.
func TestSpeakerHalfDuplexIsPerRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	speakers := func(sp SpeakerRadio) []SpeakerRadio { return []SpeakerRadio{sp} }

	// Keying the short-wave, long-range on speaker on their back: it plays.
	sw := Hear(self, keying(10, "Talker", "sw", "52.1"), nil, nil, nil,
		speakers(carriedBy("Talker", "lr", 10, 20, "52.1")),
		Intercom{}, Propagation{}, Spectator{})
	if len(sw.Speakers) != 1 {
		t.Fatalf("the other radio receives them and should play it: %+v", sw.Speakers)
	}
	// Keying the long-range that is itself on speaker: that one stays silent.
	lr := Hear(self, keying(10, "Talker", "lr", "52.1"), nil, nil, nil,
		speakers(carriedBy("Talker", "lr", 10, 20, "52.1")),
		Intercom{}, Propagation{}, Spectator{})
	if len(lr.Speakers) != 0 {
		t.Fatalf("the keyed radio must not play its own transmission: %+v", lr.Speakers)
	}
	// Somebody else's radio on the same net, standing in the same place, plays
	// whatever they key.
	other := Hear(self, keying(10, "Talker", "lr", "52.1"), nil, nil, nil,
		speakers(carriedBy("Bystander", "lr", 10, 20, "52.1")),
		Intercom{}, Propagation{}, Spectator{})
	if len(other.Speakers) != 1 {
		t.Fatalf("another player's radio should play it: %+v", other.Speakers)
	}
	// And so does one on the ground, which has no owner at all — the static and
	// Zeus radio case.
	ground := Hear(self, keying(10, "Talker", "lr", "52.1"), nil, nil, nil,
		speakers(speakerAt(10, 20, "52.1")), Intercom{}, Propagation{}, Spectator{})
	if len(ground.Speakers) != 1 {
		t.Fatalf("a radio on the ground should play it: %+v", ground.Speakers)
	}
}

// TestSpeakerUnknownKindExcludesNothing: an older server relays no kind, so the
// rule cannot tell which radio is keyed. It must then err towards playing the
// transmission — upstream's behaviour — never towards silence.
func TestSpeakerUnknownKindExcludesNothing(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	p := speaker(10, 20, "52.1")
	p.Nickname = "Talker" // no TxKinds relayed

	rc := Hear(self, p, nil, nil, nil,
		[]SpeakerRadio{carriedBy("Talker", "lr", 10, 20, "52.1")},
		Intercom{}, Propagation{}, Spectator{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("without a relayed kind nothing is excluded: %+v", rc.Speakers)
	}
}

// TestHearSelfThroughNearbySpeaker: keying a radio while another set on the net
// is on speaker next to you plays you back out of it, exactly as the people
// standing there hear you.
func TestHearSelfThroughNearbySpeaker(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	self.Nickname = "Talker"
	tx := []string{"52.1"}
	sw := map[string]string{"52.1": "sw"}

	rc := HearSelf(self, nil, tx, sw, nil, []SpeakerRadio{speakerAt(5, 20, "52.1")}, nil, Propagation{})
	if len(rc.Speakers) != 1 {
		t.Fatalf("we should hear ourselves out of the loudspeaker: %+v", rc.Speakers)
	}
	if rc.Speakers[0].Pos != (Vec3{5, 0, 0}) {
		t.Fatalf("the path is placed at the radio, got %+v", rc.Speakers[0].Pos)
	}
	// Our long-range set on speaker on our own back, while we key the short-wave:
	// a different radio, so it plays us back.
	if got := HearSelf(self, nil, tx, sw, nil,
		[]SpeakerRadio{carriedBy("Talker", "lr", 0, 20, "52.1")}, nil, Propagation{}); len(got.Speakers) != 1 {
		t.Fatalf("our other radio should monitor us: %+v", got.Speakers)
	}
	// The set we are keying does not.
	lr := map[string]string{"52.1": "lr"}
	if got := HearSelf(self, nil, tx, lr, nil,
		[]SpeakerRadio{carriedBy("Talker", "lr", 0, 20, "52.1")}, nil, Propagation{}); len(got.Speakers) != 0 {
		t.Fatalf("our own keyed radio must not monitor us: %+v", got.Speakers)
	}
	// Off frequency, out of earshot, keying nothing and being dead are all silent.
	if got := HearSelf(self, nil, tx, sw, nil, []SpeakerRadio{speakerAt(5, 20, "99.9")}, nil, Propagation{}); len(got.Speakers) != 0 {
		t.Fatalf("a speaker tuned elsewhere: %+v", got.Speakers)
	}
	if got := HearSelf(self, nil, tx, sw, nil, []SpeakerRadio{speakerAt(500, 20, "52.1")}, nil, Propagation{}); len(got.Speakers) != 0 {
		t.Fatalf("a speaker out of earshot: %+v", got.Speakers)
	}
	if got := HearSelf(self, nil, nil, nil, nil, []SpeakerRadio{speakerAt(5, 20, "52.1")}, nil, Propagation{}); len(got.Speakers) != 0 {
		t.Fatalf("keying nothing: %+v", got.Speakers)
	}
	dead := self
	dead.IsAlive = false
	if got := HearSelf(dead, nil, tx, sw, nil, []SpeakerRadio{speakerAt(5, 20, "52.1")}, nil, Propagation{}); len(got.Speakers) != 0 {
		t.Fatalf("the dead do not transmit: %+v", got.Speakers)
	}
}

// TestHearSelfThroughOwnOtherRadio is the headset half: a second radio of ours
// tuned to the net we are keying receives the transmission and is heard in-head,
// through its own filter, at its own volume and ear. No radio need be on
// speaker for this.
func TestHearSelfThroughOwnOtherRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0})
	self.Nickname = "Talker"
	tx := []string{"52.1"}
	sw := map[string]string{"52.1": "sw"}
	radios := []Radio{
		{ID: "sw:1", Kind: KindSW, Frequency: "52.1", Volume: 5, Stereo: "left", PTT: true},
		{ID: "lr:1", Kind: KindLR, Frequency: "52.1", Volume: 8, Stereo: "right"},
		{ID: "sw:2", Kind: KindSW, Frequency: "40.0", Volume: 5, Stereo: "both"},
	}

	rc := HearSelf(self, radios, tx, sw, nil, nil, nil, Propagation{})
	if len(rc.Radios) != 1 {
		t.Fatalf("only the other radio on our net receives us: %+v", rc.Radios)
	}
	got := rc.Radios[0]
	if got.ID != "lr:1" || got.Kind != KindLR || got.Stereo != "right" {
		t.Fatalf("the path carries the *receiving* radio's settings: %+v", got)
	}
	if got.Volume != RadioVolume(8) {
		t.Fatalf("volume = %v, want the receiving radio's %v", got.Volume, RadioVolume(8))
	}
	// Zero metres: nothing for the receive distortion to work on.
	if got.ErrorLevel != 0 {
		t.Fatalf("error level = %v, want a perfect signal at zero distance", got.ErrorLevel)
	}
	// Keying both of them on one net leaves nothing to receive it.
	both := []Radio{
		{ID: "sw:1", Kind: KindSW, Frequency: "52.1", Volume: 5, PTT: true},
		{ID: "lr:1", Kind: KindLR, Frequency: "52.1", Volume: 8, PTT: true},
	}
	if r := HearSelf(self, both, tx, sw, nil, nil, nil, Propagation{}); len(r.Radios) != 0 {
		t.Fatalf("a keyed radio does not receive itself: %+v", r.Radios)
	}
	// Nor does one we own that is tuned elsewhere, or none at all.
	if r := HearSelf(self, radios[2:], tx, sw, nil, nil, nil, Propagation{}); len(r.Radios) != 0 {
		t.Fatalf("an off-net radio hears nothing: %+v", r.Radios)
	}
	if r := HearSelf(self, nil, tx, sw, nil, nil, nil, Propagation{}); len(r.Radios) != 0 {
		t.Fatalf("no radios, nothing to receive us: %+v", r.Radios)
	}
}

// TestForeignSpeakers is the filter behind the "hear yourself" setting: only the
// radios on our own person drop out. Everything else is a world sound with an
// audience of its own.
func TestForeignSpeakers(t *testing.T) {
	mine := carriedBy("Talker", "lr", 0, 20, "52.1")
	theirs := carriedBy("Bystander", "lr", 10, 20, "52.1")
	ground := speakerAt(5, 20, "52.1")

	ids := func(in []SpeakerRadio) []string {
		out := make([]string, len(in))
		for i, sp := range in {
			out[i] = sp.ID
		}
		return out
	}
	for _, tc := range []struct {
		name string
		in   []SpeakerRadio
		nick string
		want []string
	}{
		{"drops only our own", []SpeakerRadio{mine, theirs, ground}, "Talker",
			[]string{theirs.ID, ground.ID}},
		{"keeps everything when we carry none", []SpeakerRadio{theirs, ground}, "Talker",
			[]string{theirs.ID, ground.ID}},
		{"drops ours in the last slot too", []SpeakerRadio{ground, mine}, "Talker",
			[]string{ground.ID}},
		{"we carry them all", []SpeakerRadio{mine}, "Talker", nil},
		// The trap: an empty nickname owns nothing. A ground radio's owner is
		// empty too, and matching those two would silence every static radio on
		// the map for a player whose name has not arrived yet.
		{"a nameless listener still hears the ground", []SpeakerRadio{ground, theirs}, "",
			[]string{ground.ID, theirs.ID}},
		{"nothing at all", nil, "Talker", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ids(ForeignSpeakers(tc.in, tc.nick))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ForeignSpeakers(%v) = %v, want %v", ids(tc.in), got, tc.want)
			}
		})
	}
}
