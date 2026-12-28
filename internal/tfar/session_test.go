package tfar

import (
	"encoding/json"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
	"maps"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// unitAt is a freshly-seen unit at a position, as handlePOS would have left one.
// Goes through newUnit rather than a literal so these units carry the same
// defaults a real POS does — voiceVolume in particular, whose zero value is
// silence rather than "unset".
func unitAt(p vec3) *unit {
	u := newUnit()
	u.pos, u.lastSeen = p, time.Now()
	return u
}

func TestParseVec(t *testing.T) {
	got := parseVec("[3214.5,8821,12.3]")
	want := vec3{3214.5, 8821, 12.3}
	if got != want {
		t.Fatalf("parseVec = %v, want %v", got, want)
	}
}

func TestParseRadioFreqs(t *testing.T) {
	got := parseRadioFreqs(`["150.000A|1|both|radio_0","152.0|2|both|x"]`)
	if want := []string{"150.000A", "152.0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parseRadioFreqs = %v, want %v", got, want)
	}
	if got := parseRadioFreqs(`["No_SW_Radio"]`); got != nil {
		t.Fatalf("placeholder should yield nil, got %v", got)
	}
}

func TestBuildStateFromTFAR(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~")
	s.dispatch("POS\tSentry\t[0,0,0]\t90\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\t0\t0~")
	s.dispatch("POS\tAlpha\t[10,0,0]\t90\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\t0\t0~")

	gs := s.buildStateNow()
	if gs.Self.Nickname != "Sentry" || gs.Self.Pos != (vec3{0, 0, 0}) {
		t.Fatalf("self = %+v", gs.Self)
	}
	if gs.Self.SpeakDistance != 40 {
		t.Fatalf("speak distance = %v, want 40", gs.Self.SpeakDistance)
	}
	if len(gs.Players) != 1 || gs.Players[0].Nickname != "Alpha" || gs.Players[0].Pos != (vec3{10, 0, 0}) {
		t.Fatalf("players = %+v", gs.Players)
	}
	if len(gs.Radios) != 1 || gs.Radios[0].Frequency != "52.1" {
		t.Fatalf("radios = %+v", gs.Radios)
	}
}

// TestSpectatorFreezesPosition pins the dead-player handling: a remote unit that
// flips to spectator is reported as not-alive and keeps its last live position,
// rather than the camera-collapsed coordinates TFAR sends for spectators.
func TestSpectatorFreezesPosition(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tSentry\twaves\t7\t1\t1\t20~")
	s.dispatch("POS\tSentry\t[0,0,0]\t0\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\tfalse\tfalse~")
	// Alpha alive at [10,0,0].
	s.dispatch("POS\tAlpha\t[10,0,0]\t90\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\tfalse\tfalse~")
	// Alpha dies: TFAR now reports them as spectating at our camera ([0,0,0]).
	s.dispatch("POS\tAlpha\t[0,0,0]\t0\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\ttrue\tfalse~")

	gs := s.buildStateNow()
	if len(gs.Players) != 1 {
		t.Fatalf("players = %+v", gs.Players)
	}
	p := gs.Players[0]
	if p.IsAlive {
		t.Fatalf("dead Alpha should report IsAlive=false: %+v", p)
	}
	if p.Pos != (vec3{10, 0, 0}) {
		t.Fatalf("dead Alpha should keep last live position [10,0,0], got %v", p.Pos)
	}
}

func TestTransmitMarksRadio(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~")
	s.dispatch("TANGENT\tPRESSED\t52.1\t3000\tdigital\tradio_0~")
	gs := s.buildStateNow()
	if !gs.Radios[0].PTT {
		t.Fatalf("radio should be keyed: %+v", gs.Radios)
	}
	// The transmit range and kind/stereo come from FREQ + TANGENT.
	if gs.Radios[0].Range != 3000 || gs.Radios[0].Kind != "sw" || gs.Radios[0].Stereo != "both" {
		t.Fatalf("radio metadata = %+v, want range 3000 / sw / both", gs.Radios[0])
	}
	s.dispatch("TANGENT\tRELEASED\t52.1\t3000\tdigital~")
	if gs := s.buildStateNow(); gs.Radios[0].PTT {
		t.Fatal("radio should be released")
	}
}

// TestTangentWakesBridge pins the latency fix: the client opens the microphone
// off this state, so a tangent edge has to post immediately rather than waiting
// out the rest of the 75 ms tick and clipping the first syllable. Signalled on
// the edge only — a held key must not wake the worker on every repeat.
func TestTangentWakesBridge(t *testing.T) {
	woke := func(s *Session) bool {
		select {
		case <-s.wake:
			return true
		default:
			return false
		}
	}
	// Every command that clears txActive has to wake too: a player who dies or
	// is force-released while keyed must stop transmitting at once.
	for _, release := range []string{
		"TANGENT\tRELEASED\t52.1\t3000\tdigital~",
		"RELEASE_ALL_TANGENTS\tSentry~",
		"KILLED\tSentry~",
	} {
		t.Run(release, func(t *testing.T) {
			s := NewSession()
			s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~")
			if woke(s) {
				t.Fatal("tuning a radio woke the worker")
			}

			s.dispatch("TANGENT\tPRESSED\t52.1\t3000\tdigital\tradio_0~")
			if !woke(s) {
				t.Fatal("key-down did not wake the worker")
			}
			// TFAR repeats PRESSED while the key is held.
			s.dispatch("TANGENT\tPRESSED\t52.1\t3000\tdigital\tradio_0~")
			if woke(s) {
				t.Fatal("a held key woke the worker again")
			}

			s.dispatch(release)
			if !woke(s) {
				t.Fatal("release did not wake the worker")
			}
			s.dispatch(release)
			if woke(s) {
				t.Fatal("a repeated release woke the worker again")
			}
		})
	}
}

// TestLongRangeRadioKind pins that LR radios (the second FREQ list) keep their
// kind and their stereo setting, and that a TANGENT_LR transmit range applies.
func TestLongRangeRadioKind(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"No_SW_Radio\"]\t[\"70.0|1|left|lr0\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~")
	gs := s.buildStateNow()
	if len(gs.Radios) != 1 {
		t.Fatalf("radios = %+v", gs.Radios)
	}
	r := gs.Radios[0]
	if r.Kind != "lr" || r.Stereo != "left" || r.Range != 20000 {
		t.Fatalf("lr radio = %+v, want kind lr / stereo left / range 20000", r)
	}
	s.dispatch("TANGENT_LR\tPRESSED\t70.0\t15000\tdigital_lr\tlr0~")
	r = s.buildStateNow().Radios[0]
	if !r.PTT || r.Range != 15000 {
		t.Fatalf("keyed lr radio = %+v, want PTT + range 15000", r)
	}
}

// radioByKind returns the single radio of the given kind, failing when there is
// not exactly one — the tests below all turn on which of two radios was touched,
// so a miscount has to be an error rather than a silent index.
func radioByKind(t *testing.T, radios []radioData, kind string) radioData {
	t.Helper()
	var found []radioData
	for _, r := range radios {
		if r.Kind == kind {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one %s radio, got %d of %+v", kind, len(found), radios)
	}
	return found[0]
}

// TestKeyingLongRangeDoesNotKeyTheShortWave is the reported bug: a short-wave and
// a long-range set both tuned to one net, and the long-range key pressed. Only
// the radio whose keybind fired may transmit, and only it may take the tangent's
// range — while the frequency was a radio's only identity, both were marked and
// the short-wave inherited the long-range reach.
func TestKeyingLongRangeDoesNotKeyTheShortWave(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\"]\t[\"67|6|0|tf_anprc155\"]\ttrue\t20\tMe~")
	s.dispatch("TANGENT_LR\tPRESSED\t67\t15000\tdigital_lr\ttf_anprc155~")

	gs := s.buildStateNow()
	if len(gs.Radios) != 2 {
		t.Fatalf("radios = %+v, want the two enumerated ones", gs.Radios)
	}
	lr := radioByKind(t, gs.Radios, "lr")
	if !lr.PTT || lr.Range != 15000 {
		t.Fatalf("lr radio = %+v, want keyed at range 15000", lr)
	}
	sw := radioByKind(t, gs.Radios, "sw")
	if sw.PTT {
		t.Fatalf("sw radio = %+v, want untouched by the long-range key", sw)
	}
	if sw.Range != 3000 {
		t.Fatalf("sw range = %v, want the short-wave default kept", sw.Range)
	}

	// And the mirror: the short-wave key must not reach the long-range set.
	s.dispatch("TANGENT_LR\tRELEASED\t67\t15000\tdigital_lr~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")
	gs = s.buildStateNow()
	if sw := radioByKind(t, gs.Radios, "sw"); !sw.PTT {
		t.Fatalf("sw radio = %+v, want keyed", sw)
	}
	if lr := radioByKind(t, gs.Radios, "lr"); lr.PTT {
		t.Fatalf("lr radio = %+v, want untouched by the short-wave key", lr)
	}
}

// TestSilencedShortWaveKeyDoesNotKeyTheLongRange is the reported bug, and the
// half of B16 that survived it: a short-wave and a long-range set on one net,
// the short-wave turned fully down, and the short-wave key pressed.
//
// A silenced radio used to be dropped at parse time, so the matcher had nothing
// of the keyed kind to find and its frequency-only rung reached for the
// long-range set instead — which took the PTT flag, had its 20 km range
// overwritten with the short-wave's 3 km, and made the local squelch click in the
// long-range timbre and the long-range radio's ear. None of it is visible to the
// player: with the long-range set on the same net they still hear everything, so
// a radio at volume 0 goes unnoticed.
func TestSilencedShortWaveKeyDoesNotKeyTheLongRange(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|0|1|tf_anprc152\"]\t[\"67|6|2|tf_anprc155\"]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")

	gs := s.buildStateNow()
	lr := radioByKind(t, gs.Radios, "lr")
	if lr.PTT {
		t.Fatalf("lr radio = %+v, want untouched by the short-wave key", lr)
	}
	if lr.Range != 20000 {
		t.Fatalf("lr range = %v, want the long-range default kept", lr.Range)
	}
	// The keyed radio is the short-wave one, as itself: its own ear is what the
	// local squelch is placed by, so "left" here is the second half of the report.
	sw := radioByKind(t, gs.Radios, "sw")
	if !sw.PTT || sw.Range != 3000 {
		t.Fatalf("sw radio = %+v, want keyed at range 3000", sw)
	}
	if sw.Stereo != "left" {
		t.Fatalf("keyed sw radio = %+v, want its own stereo setting", sw)
	}
	if sw.Volume <= 0 {
		t.Fatalf("keyed sw radio = %+v, want a usable volume rather than the off sentinel", sw)
	}

	// Releasing it puts the silenced radio back out of the payload: it is not a
	// receive path, and only the transmission kept it there.
	s.dispatch("TANGENT\tRELEASED\t67\t3000\tdigital~")
	if got := s.buildStateNow().Radios; len(got) != 1 || got[0].Kind != "lr" {
		t.Fatalf("radios = %+v, want the silenced short-wave gone again", got)
	}
}

// TestSpeakerModeShortWaveKeyDoesNotKeyTheLongRange is the same defect reached the
// other way TFAR withholds a radio it will still let you key: fnc_sendFrequencyInfo
// omits a radio switched to speakers from the FREQ array entirely. Nothing of the
// keyed kind is enumerated at all, so this pins the synthesized fallback rather
// than a match — what matters is that the long-range set is not conscripted.
func TestSpeakerModeShortWaveKeyDoesNotKeyTheLongRange(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"No_SW_Radio\"]\t[\"67|6|1|tf_anprc155\"]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")

	gs := s.buildStateNow()
	if lr := radioByKind(t, gs.Radios, "lr"); lr.PTT {
		t.Fatalf("lr radio = %+v, want untouched by the short-wave key", lr)
	}
	sw := radioByKind(t, gs.Radios, "sw")
	if !sw.PTT || sw.Range != 3000 {
		t.Fatalf("synthesized sw radio = %+v, want keyed at range 3000", sw)
	}
}

// TestBothTangentsHeldAreBothReported pins that holding two keybinds at once
// transmits on both radios, each at its own range. A single "am I keying" flag
// could only ever describe one, and the second press overwrote the first.
func TestBothTangentsHeldAreBothReported(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\"]\t[\"80|6|0|tf_anprc155\"]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")
	s.dispatch("TANGENT_LR\tPRESSED\t80\t15000\tdigital_lr\ttf_anprc155~")

	gs := s.buildStateNow()
	sw, lr := radioByKind(t, gs.Radios, "sw"), radioByKind(t, gs.Radios, "lr")
	if !sw.PTT || sw.Range != 3000 {
		t.Fatalf("sw radio = %+v, want keyed at 3000", sw)
	}
	if !lr.PTT || lr.Range != 15000 {
		t.Fatalf("lr radio = %+v, want keyed at 15000", lr)
	}
}

// TestReleaseOnlyClearsItsOwnRadio is the other half of the flat-scalar defect:
// letting go of one keybind used to end every transmission, so a player holding
// their squad net open lost it the instant they tapped the command net.
func TestReleaseOnlyClearsItsOwnRadio(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\"]\t[\"80|6|0|tf_anprc155\"]\ttrue\t20\tMe~")
	s.dispatch("TANGENT_LR\tPRESSED\t80\t15000\tdigital_lr\ttf_anprc155~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")
	s.dispatch("TANGENT\tRELEASED\t67\t3000\tdigital\ttf_anprc152~")

	gs := s.buildStateNow()
	if lr := radioByKind(t, gs.Radios, "lr"); !lr.PTT {
		t.Fatalf("lr radio = %+v, want still keyed after the sw release", lr)
	}
	if sw := radioByKind(t, gs.Radios, "sw"); sw.PTT {
		t.Fatalf("sw radio = %+v, want released", sw)
	}
}

// TestRadioIDsAreDistinctAndStable pins the two properties the client depends
// on: two radios are never the same radio, and a radio stays itself. The client
// keys a receive filter's delay line and its squelch tracking on this id, so an
// id that churned would reset both — 13 times a second, or on every dial turn.
func TestRadioIDsAreDistinctAndStable(t *testing.T) {
	const freq = "FREQ\t[\"67|6|0|tf_anprc152\",\"67|6|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~"
	s := NewSession()
	s.dispatch(freq)
	first := s.buildStateNow().Radios
	if len(first) != 2 {
		t.Fatalf("radios = %+v, want two", first)
	}
	if first[0].ID == first[1].ID {
		t.Fatalf("two radios of one class share id %q", first[0].ID)
	}

	s.dispatch(freq)
	if got := s.buildStateNow().Radios; got[0].ID != first[0].ID || got[1].ID != first[1].ID {
		t.Fatalf("ids changed on an identical FREQ: %+v then %+v", first, got)
	}

	// Retuning must not change identity: it is the same radio on a new net.
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\",\"68|6|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~")
	got := s.buildStateNow().Radios
	if got[1].Frequency != "68" {
		t.Fatalf("second radio = %+v, want it retuned to 68", got[1])
	}
	if got[1].ID != first[1].ID {
		t.Fatalf("retuning changed id %q -> %q", first[1].ID, got[1].ID)
	}
}

// TestRadioIDSurvivesASilencedSibling pins that the ordinal counts radios the
// player carries, not radios we keep. A radio at volume 0 is dropped, and if the
// ordinal were assigned after that drop the surviving radio would inherit the
// dropped one's id — resetting its DSP state from nothing but a volume knob.
func TestRadioIDSurvivesASilencedSibling(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\",\"68|6|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~")
	before := s.buildStateNow().Radios
	if len(before) != 2 {
		t.Fatalf("radios = %+v, want two", before)
	}

	s.dispatch("FREQ\t[\"67|0|0|tf_anprc152\",\"68|6|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~")
	after := s.buildStateNow().Radios
	if len(after) != 1 {
		t.Fatalf("radios = %+v, want the silenced one dropped", after)
	}
	if after[0].ID != before[1].ID {
		t.Fatalf("survivor id %q, want its own %q", after[0].ID, before[1].ID)
	}
}

// TestSynthesizedKeyedRadioHasAStableID covers the transmit-only radio buildState
// invents when a tangent names nothing we enumerated — a radio switched to
// speakers, or a FREQ that has not caught up with an inventory change. It needs an
// id like any other, and one that does not move.
//
// A radio turned fully down no longer reaches this path: it stays in the list to
// be matched, so a keyed one is now the real radio (see
// TestKeyingASilencedRadioStillTransmits). Reaching the synthesized path requires
// a radio TFAR has not enumerated at all.
func TestSynthesizedKeyedRadioHasAStableID(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"No_SW_Radio\"]\t[]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")

	gs := s.buildStateNow()
	if len(gs.Radios) != 1 || !gs.Radios[0].PTT {
		t.Fatalf("radios = %+v, want one synthesized keyed radio", gs.Radios)
	}
	id := gs.Radios[0].ID
	if id == "" {
		t.Fatal("synthesized radio has no id")
	}
	if got := s.buildStateNow().Radios[0].ID; got != id {
		t.Fatalf("synthesized id changed %q -> %q", id, got)
	}
}

// TestMatchKeyedRadioLadder exercises the matcher directly, one rung at a time.
//
// Unit-tested rather than driven through dispatch because the classname's offset
// in the TANGENT message is read from TFAR's format string and has never been
// confirmed against a capture. What the matcher does with a classname is settled;
// where the classname comes from is not, and pinning the latter here would encode
// a guess as a requirement.
func TestMatchKeyedRadioLadder(t *testing.T) {
	radios := []radioInfo{
		{freq: "67", kind: "sw", class: "tf_anprc152"},
		{freq: "67", kind: "sw", class: "tf_anprc154"},
		{freq: "67", kind: "lr", class: "tf_anprc155"},
	}
	for _, tc := range []struct {
		name string
		t    tangent
		want int
	}{
		{"classname picks between two like radios", tangent{freq: "67", kind: "sw", class: "tf_anprc154"}, 1},
		{"kind and frequency, no classname", tangent{freq: "67", kind: "lr"}, 2},
		{"a classname we do not carry falls through to kind", tangent{freq: "67", kind: "lr", class: "tf_anarc210"}, 2},
		{"frequency alone, for a kind we cannot trust", tangent{freq: "67", kind: "dd"}, 0},
		{"nothing on that net", tangent{freq: "99", kind: "sw"}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchKeyedRadio(radios, tc.t); got != tc.want {
				t.Fatalf("matchKeyedRadio = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestMatchKeyedRadioNeverCrossesTheLongRangeLine is the reported bug at the unit
// level: the last rung matches on the frequency alone, and while it ignored the
// kind a short-wave key could be attributed to the long-range set sharing its net
// — which then clicked in the long-range timbre and ear. The rung exists only for
// the short-wave/diver ambiguity (the addon does not dispatch TANGENT_DD), so it
// must find a diver radio and must not find a long-range one.
func TestMatchKeyedRadioNeverCrossesTheLongRangeLine(t *testing.T) {
	lrOnly := []radioInfo{{freq: "67", kind: "lr", class: "tf_anprc155"}}
	for _, tc := range []struct {
		name   string
		radios []radioInfo
		t      tangent
		want   int
	}{
		{"short-wave key, only a long-range radio on the net", lrOnly,
			tangent{freq: "67", kind: "sw", class: "tf_anprc152"}, -1},
		{"short-wave key with no classname either", lrOnly,
			tangent{freq: "67", kind: "sw"}, -1},
		{"diver key, only a long-range radio on the net", lrOnly,
			tangent{freq: "67", kind: "dd"}, -1},
		{"long-range key, only a short-wave radio on the net",
			[]radioInfo{{freq: "67", kind: "sw", class: "tf_anprc152"}},
			tangent{freq: "67", kind: "lr", class: "tf_anprc155"}, -1},
		{"diver key still reaches a short-wave radio",
			[]radioInfo{{freq: "67", kind: "sw", class: "tf_anprc152"}},
			tangent{freq: "67", kind: "dd"}, 0},
		{"a shared classname does not open the line either",
			[]radioInfo{{freq: "80", kind: "lr", class: "shared"}},
			tangent{freq: "67", kind: "sw", class: "shared"}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchKeyedRadio(tc.radios, tc.t); got != tc.want {
				t.Fatalf("matchKeyedRadio = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestMatchKeyedRadioPrefersTheFrequency pins the rung order between a classname
// on the wrong net and an exact frequency on the right one. TFAR emits a radio's
// additional channel as a second FREQ entry carrying the same classname, so the
// two rungs collide routinely — and the class rung used to win, attributing a
// transmission to the channel the player was not keying.
func TestMatchKeyedRadioPrefersTheFrequency(t *testing.T) {
	radios := []radioInfo{
		{freq: "80", kind: "sw", class: "tf_anprc152"}, // additional channel
		{freq: "67", kind: "sw", class: "tf_anprc154"}, // a different set, keyed net
	}
	if got := matchKeyedRadio(radios, tangent{freq: "67", kind: "sw", class: "tf_anprc152"}); got != 1 {
		t.Fatalf("matchKeyedRadio = %d, want 1 (the radio on the keyed frequency)", got)
	}
	// With nothing on the frequency at all, the classname is still the best
	// evidence there is — the rung is demoted, not deleted.
	if got := matchKeyedRadio(radios, tangent{freq: "99", kind: "sw", class: "tf_anprc152"}); got != 0 {
		t.Fatalf("matchKeyedRadio = %d, want 0 (fall back to the classname)", got)
	}
}

func TestSyncReplies(t *testing.T) {
	s := NewSession()
	if got := s.dispatch("DFRAME~"); got != "NEEDCFG" {
		t.Fatalf("DFRAME before config = %q, want NEEDCFG", got)
	}
	s.dispatch("SETCFG\tserious_channelName\tArma\tSTRING~")
	if got := s.dispatch("DFRAME~"); got != "OK" {
		t.Fatalf("DFRAME after config = %q, want OK", got)
	}
	if got := s.dispatch("TS_INFO\tPING"); got != "PONG" {
		t.Fatalf("TS_INFO PING = %q, want PONG", got)
	}
	s.setSpeaking([]string{"Alpha"})
	if got := s.dispatch("IS_SPEAKING_BULK\tAlpha\tBravo"); got != "10\t00\t" {
		t.Fatalf("IS_SPEAKING_BULK = %q, want \"10\\t00\\t\"", got)
	}
	if got := s.dispatch("IS_SPEAKING\tAlpha"); got != "10" {
		t.Fatalf("IS_SPEAKING = %q, want 10", got)
	}
}

// TestGameRunningTracksMissionData covers the mission ending without a
// MISSIONEND — aborted to the lobby, dropped by the server, addon unloaded —
// and pins that only mission data counts. TFAR gates POS and FREQ on
// getClientStateNumber, so they stop in the lobby while the settings UI and
// config refreshes keep calling us; treating any command as "in a mission" is
// what used to strand the client in the radio channel.
func TestGameRunningTracksMissionData(t *testing.T) {
	s := NewSession()
	if s.gameRunning(time.Now(), time.Second) {
		t.Fatal("no mission data yet: no mission is running")
	}
	s.dispatch(posCmd("Me", true, false))
	if !s.gameRunning(time.Now(), time.Second) {
		t.Fatal("a POS just arrived: a mission is running")
	}
	s.mu.Lock()
	s.lastGameData = time.Now().Add(-2 * time.Second)
	s.mu.Unlock()
	if s.gameRunning(time.Now(), time.Second) {
		t.Fatal("silent for twice the timeout: the mission should count as over")
	}
	// Lobby-only chatter must not resurrect it. Tower registration belongs here:
	// TFAR's antennas addon registers from an InitPost handler, which can fire
	// long before the mission is actually running.
	s.dispatch("DFRAME~")
	s.dispatch("TS_INFO\tPING")
	s.dispatch("SETCFG\tserious_channelName\tArma\tSTRING~")
	s.dispatch("RadioTwrAdd\t2:15;50000;[1000,2000,30]~")
	if s.gameRunning(time.Now(), time.Second) {
		t.Fatal("DFRAME/TS_INFO/SETCFG/RadioTwrAdd are not mission data")
	}
	// A new mission's position feed does.
	s.dispatch(posCmd("Me", true, false))
	if !s.gameRunning(time.Now(), time.Second) {
		t.Fatal("position updates resumed: a mission is running again")
	}
}

// TestResetMissionClearsStaleData pins that leaving game mode drops the last
// mission's players and un-keys the radio, so a rejoin doesn't start out with
// ghosts at their final positions or a stuck transmit.
func TestResetMissionClearsStaleData(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0|1|both|r0\"]\t[]\ttrue\t20\tMe~")
	s.dispatch("POS\tAlpha\t[10,20,0]\t90\ttrue\ttrue\tfalse\tfalse\t\t0\t1~")
	s.dispatch("TANGENT\tPRESSED\t50.0\t3000\tdigital\tr0~")
	s.setSpeaking([]string{"Alpha"})

	s.resetMission()

	gs := s.buildStateNow()
	if len(gs.Players) != 0 || len(gs.Radios) != 0 {
		t.Fatalf("state after reset = %+v, want no players and no radios", gs)
	}
	if got := s.dispatch("IS_SPEAKING\tAlpha"); got != "00" {
		t.Fatalf("IS_SPEAKING after reset = %q, want 00", got)
	}
}

// posCmd builds a POS command with the field layout TFAR actually sends (14
// fields, confirmed against a live log), for a unit on foot.
func posCmd(name string, canSpeak, spectator bool) string {
	return posCmdVehicle(name, canSpeak, spectator, noVehicle)
}

// posCmdVehicle is posCmd with an explicit field 8 — the vehicle descriptor.
func posCmdVehicle(name string, canSpeak, spectator bool, vehicle string) string {
	return posCmdFull(name, canSpeak, spectator, vehicle, 0, 0)
}

// posCmdFull is posCmd with the propagation pair too: field 9 (terrain
// interception, metres) and field 11 (object interception, a count).
func posCmdFull(name string, canSpeak, spectator bool, vehicle string, terrain, objects int) string {
	return "POS\t" + name + "\t[10,20,0]\t[0,1,0]\t" + boolStr(canSpeak) +
		"\ttrue\ttrue\t0\t" + vehicle + "\t" + strconv.Itoa(terrain) + "\t1\t" +
		strconv.Itoa(objects) + "\t" + boolStr(spectator) + "\tfalse~"
}

// vehicleRec builds a vehicle descriptor the way fnc_vehicleId.sqf does: the
// fields joined with DLE, isolation either a number or the literal "turnout",
// and the unit's velocity last.
func vehicleRec(id, isolation string, slot int) string {
	return id + vehicleFieldSep + isolation + vehicleFieldSep +
		strconv.Itoa(slot) + vehicleFieldSep + "[0,0,0]"
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func playerByName(gs gameState, name string) (playerData, bool) {
	for _, p := range gs.Players {
		if p.Nickname == name {
			return p, true
		}
	}
	return playerData{}, false
}

// TestKilledSilencesImmediately is the whole point of handling KILLED: TFAR
// fires it from a per-unit "Killed" event handler at the moment of death, while
// the spectator flag it used to rely on is set by the mission seconds later (or
// never). A dead player must be inaudible on the very next state we publish.
func TestKilledSilencesImmediately(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Alpha", true, false))

	p, ok := playerByName(s.buildStateNow(), "Alpha")
	if !ok || !p.IsAlive || p.CanSpeak == nil || !*p.CanSpeak {
		t.Fatalf("Alpha before the kill = %+v, want alive and able to speak", p)
	}

	s.dispatch("KILLED\tAlpha~")

	p, _ = playerByName(s.buildStateNow(), "Alpha")
	if p.IsAlive {
		t.Error("Alpha should be dead immediately on KILLED, without waiting for the spectator flag")
	}
	if p.CanSpeak == nil || *p.CanSpeak {
		t.Error("a killed player must not be able to speak")
	}
}

// TestCanSpeakIsSeparateFromAlive pins that the two liveness signals stay
// distinct. canSpeak also drops when a unit's head is underwater, and conflating
// that with death would put two submerged divers into spectator chat, where they
// would hear each other at full volume across the whole map.
func TestCanSpeakIsSeparateFromAlive(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Diver", false, false))

	p, _ := playerByName(s.buildStateNow(), "Diver")
	if !p.IsAlive {
		t.Error("canSpeak=false alone must not mark a unit dead")
	}
	if p.CanSpeak == nil || *p.CanSpeak {
		t.Error("canSpeak=false must be reported")
	}
}

// TestRespawnClearsKilledLatch covers the only signal we get that a dead player
// is back: TFAR computes canSpeak as (...) && (alive || spectating), so a unit
// that can speak and is not spectating must be alive again.
func TestRespawnClearsKilledLatch(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Alpha", true, false))
	s.dispatch("KILLED\tAlpha~")

	// Still dead while the corpse reports it cannot speak.
	s.dispatch(posCmd("Alpha", false, false))
	if p, _ := playerByName(s.buildStateNow(), "Alpha"); p.IsAlive {
		t.Fatal("Alpha should stay dead while canSpeak is false")
	}
	// Respawned: speaking again and not a spectator.
	s.dispatch(posCmd("Alpha", true, false))
	if p, _ := playerByName(s.buildStateNow(), "Alpha"); !p.IsAlive {
		t.Fatal("Alpha should be alive again after respawning")
	}
}

// TestKilledSelfStopsTransmitting pins that dying while keyed does not leave us
// transmitting. TFAR sends both KILLED and RELEASE_ALL_TANGENTS on death.
func TestKilledSelfStopsTransmitting(t *testing.T) {
	for _, cmd := range []string{"KILLED\tMe~", "RELEASE_ALL_TANGENTS\tMe~"} {
		t.Run(cmd, func(t *testing.T) {
			s := NewSession()
			s.dispatch("FREQ\t[\"50.0|1|both|r0\"]\t[]\ttrue\t20\tMe~")
			s.dispatch("TANGENT\tPRESSED\t50.0\t3000\tdigital\tr0~")
			if !s.buildStateNow().Radios[0].PTT {
				t.Fatal("expected to be transmitting before the kill")
			}
			s.dispatch(cmd)
			if s.buildStateNow().Radios[0].PTT {
				t.Fatal("still transmitting after " + cmd)
			}
		})
	}
}

// TestReleaseAllTangentsIgnoresRemotes: TFAR sends the command for whichever
// unit is being released, and only our own transmissions are ours to stop.
func TestReleaseAllTangentsIgnoresRemotes(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0|1|both|r0\"]\t[]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t50.0\t3000\tdigital\tr0~")
	s.dispatch("RELEASE_ALL_TANGENTS\tAlpha~")
	if !s.buildStateNow().Radios[0].PTT {
		t.Fatal("a remote unit's tangent release must not stop our transmission")
	}
}

// TestDirectSpeechTangentIsNotARadio: with TFAR_volumeModifier_forceSpeech on,
// yelling fires a synthetic tangent on a pseudo-frequency to force direct
// speech. Relaying it would advertise a transmission nobody can monitor.
func TestDirectSpeechTangentIsNotARadio(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\tdirectSpeechFreq\t0\tdirectSpeech~")
	if gs := s.buildStateNow(); len(gs.Radios) != 0 {
		t.Fatalf("directSpeechFreq became a radio: %+v", gs.Radios)
	}
}

// TestStaleUnitsExpire: TFAR stops sending POS for players who leave, and a
// remembered unit would otherwise stay audible forever at its last position.
func TestStaleUnitsExpire(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Alpha", true, false))
	if _, ok := playerByName(s.buildStateNow(), "Alpha"); !ok {
		t.Fatal("Alpha should be reported right after a POS")
	}
	s.mu.Lock()
	s.units["Alpha"].lastSeen = time.Now().Add(-2 * unitExpiry)
	s.mu.Unlock()
	if _, ok := playerByName(s.buildStateNow(), "Alpha"); ok {
		t.Fatal("Alpha should be forgotten after unitExpiry without a POS")
	}
}

// TestSelfDeathAndRespawnBeatFreq: our own alive flag comes from FREQ, which
// TFAR only sends every ~2 s. Both edges must be driven by the faster POS/KILLED
// path instead — instant on death, and no 2 s of ghost-hood after respawning.
func TestSelfDeathAndRespawnBeatFreq(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	if !s.buildStateNow().Self.IsAlive {
		t.Fatal("self should start alive")
	}

	s.dispatch("KILLED\tMe~")
	if s.buildStateNow().Self.IsAlive {
		t.Error("self should be dead on KILLED, without waiting for the next FREQ")
	}

	// Respawn: POS says we can speak again while FREQ still reports the corpse.
	s.dispatch(posCmd("Me", true, false))
	if !s.buildStateNow().Self.IsAlive {
		t.Error("self should be alive again on respawn, without waiting for the next FREQ")
	}
}

// TestSelfDeadWithoutKilledEvent: if we attached mid-mission and missed the
// KILLED event, FREQ plus a corpse that cannot speak must still read as dead.
func TestSelfDeadWithoutKilledEvent(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\tfalse\t20\tMe~")
	s.dispatch(posCmd("Me", false, false))
	if s.buildStateNow().Self.IsAlive {
		t.Fatal("FREQ alive=false with a silenced corpse should read as dead")
	}
}

// antennaByID finds a tower in the built payload.
func antennaByID(gs gameState, id string) (antennaData, bool) {
	for _, a := range gs.Antennas {
		if a.ID == id {
			return a, true
		}
	}
	return antennaData{}, false
}

// TestRadioTowerAddDel pins the RadioTwrAdd/RadioTwrDel wire format: one record
// per line, `netID;range;[x,y,z]`. The netID contains a colon, which is why the
// record separator is a semicolon — a naive split would lose it.
func TestRadioTowerAddDel(t *testing.T) {
	s := NewSession()
	s.dispatch("RadioTwrAdd\t2:15;50000;[1000,2000,30]\n3:4;1000;[0,0,0]~")
	gs := s.buildStateNow()
	if len(gs.Antennas) != 2 {
		t.Fatalf("want two towers, got %+v", gs.Antennas)
	}
	// Sorted by netID, so the payload does not reshuffle between ticks.
	if gs.Antennas[0].ID != "2:15" || gs.Antennas[1].ID != "3:4" {
		t.Fatalf("towers should be sorted by netID, got %+v", gs.Antennas)
	}
	a, ok := antennaByID(gs, "2:15")
	if !ok || a.Range != 50000 || a.Pos != (vec3{1000, 2000, 30}) {
		t.Fatalf("unexpected tower: %+v", a)
	}

	s.dispatch("RadioTwrDel\t2:15~")
	gs = s.buildStateNow()
	if len(gs.Antennas) != 1 || gs.Antennas[0].ID != "3:4" {
		t.Fatalf("only 2:15 should have gone, got %+v", gs.Antennas)
	}
}

// TestRadioTowerReAddUpdatesInPlace covers a tower re-registering (TFAR can
// re-push on re-init): keyed by netID, so it must update rather than duplicate.
func TestRadioTowerReAddUpdatesInPlace(t *testing.T) {
	s := NewSession()
	s.dispatch("RadioTwrAdd\t2:15;50000;[0,0,0]~")
	s.dispatch("RadioTwrAdd\t2:15;800;[500,500,0]~")
	gs := s.buildStateNow()
	if len(gs.Antennas) != 1 {
		t.Fatalf("re-adding the same netID must not duplicate it: %+v", gs.Antennas)
	}
	if gs.Antennas[0].Range != 800 || gs.Antennas[0].Pos != (vec3{500, 500, 0}) {
		t.Fatalf("re-add should have updated the tower, got %+v", gs.Antennas[0])
	}
}

// TestRadioTowerMalformedIgnored keeps a mission with a broken tower from taking
// the rest of them down with it. A tower with no usable range is dropped rather
// than defaulted: TFAR has no default, and inventing one would hand a
// misconfigured mission silent global coverage.
func TestRadioTowerMalformedIgnored(t *testing.T) {
	s := NewSession()
	s.dispatch("RadioTwrAdd~")
	s.dispatch("RadioTwrAdd\t~")
	s.dispatch("RadioTwrAdd\t2:15;50000\n;500;[0,0,0]\n4:1;nonsense;[0,0,0]\n" +
		"5:1;0;[0,0,0]\n6:1;2000;[10,20,0]~")
	gs := s.buildStateNow()
	if len(gs.Antennas) != 1 || gs.Antennas[0].ID != "6:1" {
		t.Fatalf("only the well-formed tower should survive, got %+v", gs.Antennas)
	}
}

// TestResetMissionClearsTowers pins that a mission's towers do not outlive it —
// the next mission re-registers its own from its own InitPost handlers.
func TestResetMissionClearsTowers(t *testing.T) {
	s := NewSession()
	s.dispatch("RadioTwrAdd\t2:15;50000;[0,0,0]~")
	s.resetMission()
	if gs := s.buildStateNow(); len(gs.Antennas) != 0 {
		t.Fatalf("towers should not survive the mission: %+v", gs.Antennas)
	}
}

// speakerRec builds one SPEAKERS record for a radio on the ground, in a ground
// container or in a vehicle: six fields, an empty owner and a real getPosASL
// (fnc_sendSpeakerRadios.sqf). Fields inside a record are separated by newlines;
// records by the vertical tab.
func speakerRec(id, freqs, pos, volume string) string {
	return id + "\n" + freqs + "\n\n" + pos + "\n" + volume + "\nno"
}

// carriedRec builds the other layout: a radio carried by a player, which sends
// seven fields, the owner's name, an *empty* position and the owner's own ASL
// height (fnc_preparePositionCoordinates.sqf). The position has to be resolved
// from the owner.
func carriedRec(id, freqs, owner, volume, ownerZ string) string {
	return id + "\n" + freqs + "\n" + owner + "\n[]\n" + volume + "\nno\n" + ownerZ
}

func speakerByID(gs gameState, id string) (speakerRadioData, bool) {
	for _, sp := range gs.SpeakerRadios {
		if sp.ID == id {
			return sp, true
		}
	}
	return speakerRadioData{}, false
}

// TestSpeakersParse pins the record layout: id, pipe-separated frequencies,
// owner, position, volume, vehicle — and the audible radius resolved from
// TFAR's volume curve rather than shipped as a raw volume.
func TestSpeakersParse(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A|51.0A", "[100,200,30]", "10") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 1 {
		t.Fatalf("want one speaker, got %+v", gs.SpeakerRadios)
	}
	sp := gs.SpeakerRadios[0]
	if sp.ID != "2:15" || sp.Pos != (vec3{100, 200, 30}) {
		t.Fatalf("unexpected speaker: %+v", sp)
	}
	if !reflect.DeepEqual(sp.Frequencies, []string{"50.0A", "51.0A"}) {
		t.Fatalf("frequencies = %v, want both tuned frequencies", sp.Frequencies)
	}
	// Volume 10 with the default TF_speakerDistance of 20: 10/10 * 20.
	if sp.Range != 20 {
		t.Fatalf("range = %v, want 20", sp.Range)
	}
}

// TestSpeakersRecordSeparatorIsVerticalTab is the highest-value test here: the
// two separators are the reverse of the tower verbs', and swapping them parses
// the whole payload as one malformed record and silently yields no speakers.
func TestSpeakersRecordSeparatorIsVerticalTab(t *testing.T) {
	s := NewSession()
	// One record — its own fields are newline-separated, which must not be read
	// as a record boundary.
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A", "[0,0,0]", "10") + "~")
	if got := len(s.buildStateNow().SpeakerRadios); got != 1 {
		t.Fatalf("newline-separated fields must stay one speaker, got %d", got)
	}
	// Two records, separated by the vertical tab.
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A", "[0,0,0]", "10") +
		"\x0b" + speakerRec("3:4", "60.0A", "[10,0,0]", "10") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 2 {
		t.Fatalf("want two speakers, got %+v", gs.SpeakerRadios)
	}
	if gs.SpeakerRadios[0].ID != "2:15" || gs.SpeakerRadios[1].ID != "3:4" {
		t.Fatalf("speakers should be sorted by id, got %+v", gs.SpeakerRadios)
	}
}

// TestSpeakersReplaceWholesale pins that this verb is full state, not a delta:
// TFAR clears its whole map and reinserts, so a radio switched out of speaker
// mode has to disappear on the next update.
func TestSpeakersReplaceWholesale(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A", "[0,0,0]", "10") +
		"\x0b" + speakerRec("3:4", "60.0A", "[10,0,0]", "10") + "~")
	s.dispatch("SPEAKERS\t" + speakerRec("3:4", "60.0A", "[10,0,0]", "10") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 1 {
		t.Fatalf("the omitted speaker should be gone, got %+v", gs.SpeakerRadios)
	}
	if _, ok := speakerByID(gs, "3:4"); !ok {
		t.Fatalf("wrong speaker survived: %+v", gs.SpeakerRadios)
	}
	// An empty payload means "no speakers", not "nothing to say".
	s.dispatch("SPEAKERS\t~")
	if got := s.buildStateNow().SpeakerRadios; len(got) != 0 {
		t.Fatalf("an empty payload should clear the set, got %+v", got)
	}
}

// TestSpeakersMalformedIgnored keeps one broken record from taking the rest of
// the payload down with it.
func TestSpeakersMalformedIgnored(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS~")
	s.dispatch("SPEAKERS\t" +
		"2:15\n50.0A\n\n[0,0,0]" + // too few fields
		"\x0b" + speakerRec("", "50.0A", "[0,0,0]", "10") + // no id
		"\x0b" + speakerRec("4:1", "50.0A", "[0,0,0]", "nonsense") + // bad volume
		"\x0b" + speakerRec("5:1", "50.0A", "[0,0,0]", "0") + // turned fully down
		"\x0b" + speakerRec("6:1", "", "[0,0,0]", "10") + // no frequencies
		"\x0b" + speakerRec("7:1", "50.0A", "[10,20,0]", "10") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 1 || gs.SpeakerRadios[0].ID != "7:1" {
		t.Fatalf("only the well-formed record should survive, got %+v", gs.SpeakerRadios)
	}
}

// TestSpeakersUnderwaterDropped covers TFAR's "speakers don't work underwater".
// The trailing field is the *owner's* height, not a water level, so it is only
// meaningful — and only present — on a carried record. The addon filters the
// ground and vehicle passes itself, and only enumerates a carried radio the
// depth allows, so this is a backstop for an owner it let through.
func TestSpeakersUnderwaterDropped(t *testing.T) {
	s := NewSession()
	s.units["Diver"] = unitAt(vec3{0, 0, -5})
	s.units["Walker"] = unitAt(vec3{10, 0, 10})
	s.dispatch("SPEAKERS\t" + carriedRec("2:15", "50.0A", "Diver", "10", "-5") +
		"\x0b" + carriedRec("3:4", "50.0A", "Walker", "10", "10") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 1 || gs.SpeakerRadios[0].Owner != "Walker" {
		t.Fatalf("the submerged speaker should be dropped, got %+v", gs.SpeakerRadios)
	}
}

// Since November 2026 TFAR's radios have a volume of their own for the
// additional channel, and one on speaker with two volumes comes as two records
// under one id, on the ground as when carried. The second used to replace the
// first, and one of the two channels was silent.
func TestASpeakerWithAVolumeForEachChannelPlaysBoth(t *testing.T) {
	s := NewSession()
	s.units["Miller"] = unitAt(vec3{3000, 4000, 5})
	s.dispatch("SPEAKERS\t" + strings.Join([]string{
		"2:20\n59.5_blu\nMiller\n[]\n6\nno\n5",
		"2:20\n61_blu\nMiller\n[]\n3\nno\n5",
		"tf_anprc152_7\n50_blu\n\n[1,2,3]\n5\nno",
		"tf_anprc152_7\n51_blu\n\n[1,2,3]\n10\nno",
		"tf_anprc152_8\n50_blu|51_blu\n\n[1,2,3]\n5\nno",
	}, speakerRecordSep) + "~")
	got, ids := map[string]float64{}, map[string]bool{}
	for _, sp := range s.buildStateNow().SpeakerRadios {
		got[strings.Join(sp.Frequencies, "|")] = sp.Range
		ids[sp.ID] = true
	}
	want := map[string]float64{"59.5_blu": 12, "61_blu": 6, "50_blu": 10, "51_blu": 20, "50_blu|51_blu": 10}
	if !maps.Equal(got, want) || len(ids) != 5 {
		t.Errorf("heard %v with %d ids, want %v", got, len(ids), want)
	}
	// The same radio said twice is one.
	s.dispatch("SPEAKERS\t" + strings.Repeat("r\n50\n\n[1,2,3]\n5\nno"+speakerRecordSep, 3) + "~")
	if n := len(s.buildStateNow().SpeakerRadios); n != 1 {
		t.Errorf("a radio named three times plays %d times", n)
	}
}

// TestSpeakersCarriedTakePositionFromOwner is the regression for radios on
// speaker in someone's inventory being silently inaudible: the addon sends them
// with no position at all, and reading the trailing owner height as a water
// level dropped every one of them as submerged.
//
// The payload is the one an actual mission produced, but for the name.
func TestSpeakersCarriedTakePositionFromOwner(t *testing.T) {
	s := NewSession()
	s.units["[ABC] Miller"] = unitAt(vec3{3000, 4000, 5.50144})
	s.dispatch("SPEAKERS\t2:20\n59.5_bluefor\n[ABC] Miller\n[]\n6\nno\n5.50144~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 1 {
		t.Fatalf("a carried speaker must survive, got %+v", gs.SpeakerRadios)
	}
	sp := gs.SpeakerRadios[0]
	if sp.Pos != (vec3{3000, 4000, 5.50144}) {
		t.Fatalf("pos = %v, want the owner's position", sp.Pos)
	}
	if sp.Owner != "[ABC] Miller" {
		t.Fatalf("owner = %q, want it carried through for the half-duplex rule", sp.Owner)
	}
	// Volume 6 with the default TF_speakerDistance of 20: 6/10 * 20.
	if sp.Range != 12 {
		t.Fatalf("range = %v, want 12", sp.Range)
	}
	// The owner moves; the speaker moves with them.
	s.units["[ABC] Miller"].pos = vec3{3010, 4000, 5.5}
	if got := s.buildStateNow().SpeakerRadios[0].Pos; got != (vec3{3010, 4000, 5.5}) {
		t.Fatalf("pos = %v, want the owner's new position", got)
	}
}

// TestSpeakersCarriedUnknownOwnerDropped: with no position of its own and no
// owner to take one from, the record has nowhere to be. Emitting it anyway would
// put a loudspeaker at the map origin.
func TestSpeakersCarriedUnknownOwnerDropped(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS\t" + carriedRec("2:15", "50.0A", "Ghost", "10", "5") + "~")
	if got := s.buildStateNow().SpeakerRadios; len(got) != 0 {
		t.Fatalf("a speaker whose owner we do not track should be dropped, got %+v", got)
	}
	// And no position, no owner is malformed outright.
	s.dispatch("SPEAKERS\t" + carriedRec("3:4", "50.0A", "", "10", "5") + "~")
	if got := s.buildStateNow().SpeakerRadios; len(got) != 0 {
		t.Fatalf("an ownerless record with no position should be dropped, got %+v", got)
	}
}

// TestSpeakersCarriedSameClassDoNotCollide: a carried short-wave radio is
// identified by its item classname, so two players carrying the same model on
// speaker arrive under one id. Keying the map by it alone silently dropped one
// of them.
func TestSpeakersCarriedSameClassDoNotCollide(t *testing.T) {
	s := NewSession()
	s.units["Alice"] = unitAt(vec3{0, 0, 5})
	s.units["Bob"] = unitAt(vec3{100, 0, 5})
	s.dispatch("SPEAKERS\t" +
		carriedRec("TFAR_anprc152_1", "50.0A", "Alice", "10", "5") +
		"\x0b" + carriedRec("TFAR_anprc152_1", "50.0A", "Bob", "10", "5") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 2 {
		t.Fatalf("both carriers should have a speaker, got %+v", gs.SpeakerRadios)
	}
	if gs.SpeakerRadios[0].Pos == gs.SpeakerRadios[1].Pos {
		t.Fatalf("the two speakers should be where their owners are, got %+v", gs.SpeakerRadios)
	}
}

// TestSpeakerAudibleRange pins TFAR's curve, including the discontinuity at 20
// where the volume stops scaling the setting and becomes the distance itself.
func TestSpeakerAudibleRange(t *testing.T) {
	cases := []struct{ volume, cfg, want float64 }{
		{10, 20, 20},   // the default: volume 10 gives exactly TF_speakerDistance
		{5, 20, 10},    // below it, the volume scales the setting
		{10, 40, 40},   // a mission that raised the setting
		{20, 20, 38},   // at the threshold the curve switches to volume * 1.9
		{100, 20, 190}, // and tops out here
		{10, 0, 20},    // no setting yet: fall back to the default
	}
	for _, c := range cases {
		if got := speakerAudibleRange(c.volume, c.cfg); got != c.want {
			t.Errorf("speakerAudibleRange(%v, %v) = %v, want %v",
				c.volume, c.cfg, got, c.want)
		}
	}
}

// TestFreqParsesSpeakerDistance pins TF_speakerDistance at the end of the FREQ
// tail, and that a short or garbled message leaves the default in place rather
// than zeroing every speaker's range.
func TestFreqParsesSpeakerDistance(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t40\tSentry\twaves\t7\t1\t1\t45~")
	s.mu.Lock()
	got := s.speakerDist
	s.mu.Unlock()
	if got != 45 {
		t.Fatalf("speakerDist = %v, want 45 from the FREQ tail", got)
	}
	// A short FREQ carries no tail at all.
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.mu.Lock()
	got = s.speakerDist
	s.mu.Unlock()
	if got != defaultSpeakerDistance {
		t.Fatalf("speakerDist = %v, want the default with no tail", got)
	}
}

func TestResetMissionClearsSpeakers(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A", "[0,0,0]", "10") + "~")
	s.resetMission()
	if got := s.buildStateNow().SpeakerRadios; len(got) != 0 {
		t.Fatalf("speakers should not survive the mission: %+v", got)
	}
}

// TestSpeakersExpire covers the addon going quiet rather than sending an empty
// set: nothing else would ever clear a speaker that has been switched off.
func TestSpeakersExpire(t *testing.T) {
	s := NewSession()
	s.dispatch("SPEAKERS\t" + speakerRec("2:15", "50.0A", "[0,0,0]", "10") + "~")
	s.mu.Lock()
	s.speakersSeen = time.Now().Add(-2 * speakerExpiry)
	s.mu.Unlock()
	if got := s.buildStateNow().SpeakerRadios; len(got) != 0 {
		t.Fatalf("an unrestated speaker set should expire: %+v", got)
	}
}

// TestAutoMoveSpectator pins the noAutomoveSpectator gate on 1.0, where the
// mission can state it: TFAR's ServiceThread keeps pulling the client into the
// serious channel for the whole mission and only stands down for a spectator
// with the setting on. With the setting off — including "never sent", which is
// TFAR's own default — a spectator is moved, exactly as upstream moves them.
//
// What counts as a spectator here is stricter than upstream's: TFAR's
// isSpectating is POS token 12 (TFAR_forceSpectator) alone, which KILLED does
// not set, so a merely-killed player is held back by a setting that would not
// have held them upstream. That deviation is deliberate — the channel they would
// be pinned in holds nobody they can hear — but it binds only where the mission
// asked for the gate. 0.9.12, which can state nothing, is TestLegacyDeadAreNotMoved.
func TestAutoMoveSpectator(t *testing.T) {
	cases := []struct {
		name      string
		cfg       string // value of the noAutomoveSpectator SETCFG, "" = never sent
		spectator bool
		killed    bool
		want      bool
	}{
		{"setting never sent, spectating", "", true, false, true},
		{"setting off explicitly, spectating", "false", true, false, true},
		{"setting on, spectating", "true", true, false, false},
		{"setting on as 1, spectating", "1", true, false, false},
		{"setting on, playing", "true", false, false, true},
		{"setting off, playing", "", false, false, true},
		{"setting on, killed but not spectating", "true", false, true, false},
		{"setting off, killed but not spectating", "", false, true, true},
	}
	for _, c := range cases {
		s := NewSession()
		if c.cfg != "" {
			s.dispatch("SETCFG\tnoAutomoveSpectator\t" + c.cfg + "\tBOOL~")
		}
		s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
		s.dispatch(posCmd("Me", !c.spectator, c.spectator))
		if c.killed {
			s.dispatch("KILLED\tMe~")
		}
		s.mu.Lock()
		got := s.autoMoveLocked()
		s.mu.Unlock()
		if got != c.want {
			t.Errorf("%s: autoMove = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestAutoMoveWithoutSelfUnit covers the window before our own POS arrives: with
// nothing to judge, the move must be allowed rather than silently suppressed for
// the whole mission.
func TestAutoMoveWithoutSelfUnit(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tnoAutomoveSpectator\ttrue\tBOOL~")
	s.mu.Lock()
	got := s.autoMoveLocked()
	s.mu.Unlock()
	if !got {
		t.Fatal("autoMove should default to allowed before we know our own state")
	}
}

// TestBuildStateCarriesAutoMove pins the field onto the wire: the client
// re-reads it on every update, so a spectator flag that flips mid-mission takes
// effect without another session post.
func TestBuildStateCarriesAutoMove(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tnoAutomoveSpectator\ttrue\tBOOL~")
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	if gs := s.buildStateNow(); gs.AutoMove == nil || !*gs.AutoMove {
		t.Fatalf("a living player should be movable, got %v", gs.AutoMove)
	}
	s.dispatch(posCmd("Me", true, true)) // now spectating
	if gs := s.buildStateNow(); gs.AutoMove == nil || *gs.AutoMove {
		t.Fatalf("a spectator must not be moved, got %v", gs.AutoMove)
	}
}

// TestAutoMoveReopensOnRespawn pins the way back. Gating the move on death would
// be a trap if it never lifted: a player who respawns has to be returned to the
// radio channel without rejoining the session. The setting is on, since on 1.0
// that is what closes the gate in the first place.
func TestAutoMoveReopensOnRespawn(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG	noAutomoveSpectator	true	BOOL~")
	s.dispatch("FREQ	[]	[]	true	20	Me~")
	s.dispatch(posCmd("Me", true, false))
	s.dispatch("KILLED	Me~")
	if gs := s.buildStateNow(); gs.AutoMove == nil || *gs.AutoMove {
		t.Fatalf("a killed player must not be moved, got %v", gs.AutoMove)
	}
	s.dispatch(posCmd("Me", true, false)) // respawned: canSpeak, not spectating
	if gs := s.buildStateNow(); gs.AutoMove == nil || !*gs.AutoMove {
		t.Fatalf("a respawned player belongs back in the radio channel, got %v", gs.AutoMove)
	}
}

// TestRejoinLatchStopsChannelBounce reproduces the reported flap: on leaving a
// mission the client was moved back to its own channel, immediately dragged
// into the radio channel again, and only settled a few seconds later. MISSIONEND
// arrives while position updates are still draining, so the worker rejoined on
// that tail and then left again once it dried up.
func TestRejoinLatchStopsChannelBounce(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tserious_channelName\tTaskForceRadio\tSTRING~")
	s.dispatch(posCmd("Me", true, false))
	if !s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("expected a running mission")
	}

	// Mission ends; the worker leaves and latches.
	s.dispatch("MISSIONEND~")
	s.blockRejoin(time.Now())

	// Trailing position updates keep arriving for a moment. They must not
	// trigger a rejoin.
	s.dispatch(posCmd("Me", true, false))
	s.mu.Lock()
	running := !s.lastGameData.IsZero()
	s.mu.Unlock()
	if !s.rejoinBlocked(time.Now()) || !running {
		t.Fatal("expected to still be latched while mission data drains")
	}

	// Data dries up in the slotting screen: the latch lifts.
	s.mu.Lock()
	s.lastGameData = time.Now().Add(-2 * gameGoneTimeout)
	s.mu.Unlock()
	if s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("mission data should be stale in the slotting screen")
	}
	s.allowRejoin()

	// Next mission starts and joins normally.
	s.dispatch(posCmd("Me", true, false))
	if s.rejoinBlocked(time.Now()) || !s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("a new mission should be free to join")
	}
}

// TestRejoinLatchExpires covers the mission that ends without its data ever
// going quiet — a scripted ending while the world keeps running, or a mission
// change whose next POS lands inside gameGoneTimeout. The latch is only ever
// lifted early by data stopping, so without a deadline the client would sit out
// the whole next mission in its own channel.
func TestRejoinLatchExpires(t *testing.T) {
	if rejoinLatchMax <= gameGoneTimeout {
		t.Fatalf("rejoinLatchMax (%s) must outlive gameGoneTimeout (%s), or the "+
			"latch expires while the last mission's data still reads as running",
			rejoinLatchMax, gameGoneTimeout)
	}
	s := NewSession()
	s.dispatch("SETCFG\tserious_channelName\tTaskForceRadio\tSTRING~")
	s.dispatch(posCmd("Me", true, false))
	s.dispatch("MISSIONEND~")
	s.blockRejoin(time.Now())
	if !s.rejoinBlocked(time.Now()) {
		t.Fatal("expected the latch to hold right after the mission ended")
	}

	// Position updates never stop, so the "data dried up" path never runs.
	s.mu.Lock()
	s.rejoinBlockedUntil = time.Now().Add(-time.Millisecond)
	s.mu.Unlock()
	s.dispatch(posCmd("Me", true, false))
	if s.rejoinBlocked(time.Now()) {
		t.Fatal("the latch must expire on its own, not wait for a gap that never comes")
	}
	if !s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("data is still flowing: the mission counts as running")
	}
}

// TestNextAction pins the session state machine, in particular that a
// MISSIONEND arriving with no session to leave still latches: it used to be
// read and thrown away, so the position updates draining from the mission that
// just ended dragged the client straight back into the radio channel.
func TestNextAction(t *testing.T) {
	const ch = "TaskForceRadio"
	cases := []struct {
		name                   string
		ended, active, running bool
		blocked                bool
		channel                string
		want                   action
	}{
		{"live mission", false, true, true, false, ch, actPostState},
		{"mission ended in a session", true, true, true, false, ch, actLeave},
		{"data stopped in a session", false, true, false, false, ch, actLeave},
		{"mission ended out of a session", true, false, true, false, ch, actLatch},
		{"mission running, free to join", false, false, true, false, ch, actJoin},
		{"latched out", false, false, true, true, ch, actWait},
		{"no channel from SETCFG yet", false, false, true, false, "", actWait},
		{"lobby", false, false, false, false, ch, actWait},
	}
	for _, c := range cases {
		if got := nextAction(c.ended, c.active, c.running, c.blocked, c.channel); got != c.want {
			t.Errorf("%s: nextAction = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestRadioStereoAndVolumeDecoded pins the TFAR radio token encoding:
// "<freq><code>|<volume 0..10>|<stereo>|<classname>", where stereo is a number
// (0 both, 1 left, 2 right) and volume runs through the plugin's curve. Passing
// the raw digits through as ear names is why every radio played in both ears.
func TestRadioStereoAndVolumeDecoded(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A|10|1|tf_anprc152\",\"51.0A|6|2|tf_anprc152\"]" +
		"\t[\"70.0A|3|0|tf_anprc155\"]\ttrue\t20\tMe~")
	radios := s.buildStateNow().Radios
	if len(radios) != 3 {
		t.Fatalf("want 3 radios, got %+v", radios)
	}
	byFreq := map[string]radioData{}
	for _, r := range radios {
		byFreq[r.Frequency] = r
	}
	for _, tc := range []struct {
		freq   string
		stereo string
		volume float64 // helpers::volumeMultiplifier: ((v+1)/10)^4
	}{
		// Volume 10 exceeds unity on purpose: TFAR feeds this into the radio
		// effect as an input trim and clamps afterwards, and so do we (see
		// audio.mixRadioPathLocked). Clamping it here would flatten the top of
		// the volume knob.
		{"50.0A", "left", 1.4641},  // volume 10
		{"51.0A", "right", 0.2401}, // volume 6
		{"70.0A", "both", 0.0256},  // volume 3
	} {
		got := byFreq[tc.freq]
		if got.Stereo != tc.stereo {
			t.Errorf("%s stereo = %q, want %q", tc.freq, got.Stereo, tc.stereo)
		}
		if math.Abs(got.Volume-tc.volume) > 1e-9 {
			t.Errorf("%s volume = %v, want %v", tc.freq, got.Volume, tc.volume)
		}
	}
}

// TestRadioAtZeroVolumeIsDropped: TFAR's volume curve bottoms out at 0.0001,
// not silence, so a radio turned fully down would otherwise stay faintly
// audible — and the game API reads a non-positive volume as "unset" and would
// restore it to unity. A radio at 0 must not be reported at all.
func TestRadioAtZeroVolumeIsDropped(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A|6|1|tf_anprc152\",\"51.0A|0|0|tf_anprc152\"]" +
		"\t[\"70.0A|0|0|tf_anprc155\"]\ttrue\t20\tMe~")
	radios := s.buildStateNow().Radios
	if len(radios) != 1 {
		t.Fatalf("only the audible radio should be reported, got %+v", radios)
	}
	if radios[0].Frequency != "50.0A" {
		t.Errorf("kept the wrong radio: %+v", radios[0])
	}
}

// TestKeyingASilencedRadioStillTransmits: volume is a receive setting. Turning
// a radio down must not stop it transmitting, so a silenced radio has to reappear
// in the payload for as long as its key is held — as itself, carrying the id and
// ear the local squelch is built from, rather than as a stand-in.
func TestKeyingASilencedRadioStillTransmits(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A|0|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	if got := s.buildStateNow().Radios; len(got) != 0 {
		t.Fatalf("radios = %+v, want the silenced one absent while unkeyed", got)
	}
	s.dispatch("TANGENT\tPRESSED\t50.0A\t3000\tdigital~")
	radios := s.buildStateNow().Radios
	if len(radios) != 1 {
		t.Fatalf("want the keyed radio re-added, got %+v", radios)
	}
	if !radios[0].PTT || radios[0].Frequency != "50.0A" {
		t.Errorf("keyed radio = %+v, want 50.0A transmitting", radios[0])
	}
	if radios[0].ID != "sw:tf_anprc152#0" {
		t.Errorf("keyed radio = %+v, want the enumerated radio's own id", radios[0])
	}
}

// TestRadioDefaultsSurviveShortTokens: a token without volume/stereo must not
// mute a radio or throw its ear placement away.
func TestRadioDefaultsSurviveShortTokens(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A\"]\t[]\ttrue\t20\tMe~")
	r := s.buildStateNow().Radios[0]
	if r.Stereo != "both" || r.Volume != 1 {
		t.Fatalf("bare token = %+v, want stereo both at unity", r)
	}
}

// TestDeadPlayerStopsTransmitting is the listener-visible half of dying mid-
// transmission: our own client is authoritative about whether we are keying, so
// it must stop publishing the transmission even if TFAR never releases the
// tangent (the player died still holding the key).
func TestDeadPlayerStopsTransmitting(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A|6|0|r0\"]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	s.dispatch("TANGENT\tPRESSED\t50.0A\t3000\tdigital\tr0~")
	if !s.buildStateNow().Radios[0].PTT {
		t.Fatal("expected to be transmitting before the kill")
	}

	// Killed while still holding the tangent: no RELEASED will ever arrive.
	s.dispatch(posCmd("Me", false, false))
	s.mu.Lock()
	s.alive = false
	s.mu.Unlock()

	gs := s.buildStateNow()
	if gs.Self.IsAlive {
		t.Fatal("self should be dead")
	}
	for _, r := range gs.Radios {
		if r.PTT {
			t.Fatalf("a dead player must not transmit: %+v", r)
		}
	}
}

// Vehicle descriptor (POS field 8) and the intercom settings.
//
// The descriptor is fnc_vehicleId.sqf's output, parsed the way
// clientData::setVehicleId does (ts/src/clientData.hpp:349-371).

func TestVehicleDescriptorParsed(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false, vehicleRec("2:390", "0.6", 1)))

	v := s.buildStateNow().Self.Vehicle
	if v == nil {
		t.Fatal("a unit in a vehicle must report one")
	}
	if v.ID != "2:390" || v.Isolation != 0.6 || v.TurnedOut {
		t.Fatalf("vehicle = %+v, want id 2:390 isolation 0.6 not turned out", v)
	}
	if v.IntercomSlot == nil || *v.IntercomSlot != 1 {
		t.Fatalf("IntercomSlot = %v, want 1", v.IntercomSlot)
	}
}

// TestVehicleDescriptorNoMeansNoVehicle covers the magic value the addon sends
// for a unit on foot and for every spectator (fnc_preparePositionCoordinates.sqf:31).
func TestVehicleDescriptorNoMeansNoVehicle(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	if v := s.buildStateNow().Self.Vehicle; v != nil {
		t.Fatalf(`"no" must omit the vehicle entirely, got %+v`, v)
	}
}

// TestVehicleDescriptorTurnoutIsZeroIsolation pins the string TFAR sends in place
// of a number for a unit with its head out of the hatch. It means isolation 0 but
// stays distinguishable, which is exactly why upstream kept it a string
// (fnc_vehicleId.sqf:49). A turned-out commander is still on the intercom.
func TestVehicleDescriptorTurnoutIsZeroIsolation(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false, vehicleRec("2:390", turnedOutIsolation, 0)))

	v := s.buildStateNow().Self.Vehicle
	if v == nil || !v.TurnedOut || v.Isolation != 0 {
		t.Fatalf("vehicle = %+v, want turned out with isolation 0", v)
	}
	if v.IntercomSlot == nil || *v.IntercomSlot != 0 {
		t.Fatalf("turning out must not drop the intercom slot: %v", v.IntercomSlot)
	}
}

// TestVehicleDescriptorSlotZeroIsSent pins that slot 0 — "Cargo", a real channel —
// survives to the wire. It is the case a plain int with omitempty would lose.
func TestVehicleDescriptorSlotZeroIsSent(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Alpha", true, false, vehicleRec("2:390", "1", 0)))

	p, ok := playerByName(s.buildStateNow(), "Alpha")
	if !ok || p.Vehicle == nil || p.Vehicle.IntercomSlot == nil {
		t.Fatalf("player = %+v", p)
	}
	if *p.Vehicle.IntercomSlot != 0 {
		t.Fatalf("slot = %d, want 0", *p.Vehicle.IntercomSlot)
	}
}

// TestVehicleDescriptorNoIntercom covers a vehicle with TFAR_hasIntercom unset,
// and the "Disabled" ACE self-action: both send -1.
func TestVehicleDescriptorNoIntercom(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false, vehicleRec("2:390", "0.1", noIntercomSlot)))

	v := s.buildStateNow().Self.Vehicle
	if v == nil || v.IntercomSlot == nil || *v.IntercomSlot != noIntercomSlot {
		t.Fatalf("vehicle = %+v, want slot -1 (in a vehicle, no intercom)", v)
	}
}

// TestVehicleDescriptorShortKeepsPreviousState pins upstream's handling of a
// malformed descriptor: `return; //I don't listen to morons!!` — a dropped update,
// not a report of having left the vehicle. Clearing it instead would drop a crew
// off the intercom for a frame on any garbled POS.
func TestVehicleDescriptorShortKeepsPreviousState(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false, vehicleRec("2:390", "0.6", 1)))
	// Two fields instead of three.
	s.dispatch(posCmdVehicle("Me", true, false, "2:390"+vehicleFieldSep+"0.6"))

	v := s.buildStateNow().Self.Vehicle
	if v == nil || v.ID != "2:390" || v.IntercomSlot == nil || *v.IntercomSlot != 1 {
		t.Fatalf("a malformed descriptor must leave the last one standing: %+v", v)
	}
}

// TestVehicleDescriptorUnparseableSlot: the slot is the one field that decides
// audibility, so anything that is not an integer has to fall back to "no
// intercom" rather than to zero.
func TestVehicleDescriptorUnparseableSlot(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false,
		"2:390"+vehicleFieldSep+"0.6"+vehicleFieldSep+"gunner"))

	v := s.buildStateNow().Self.Vehicle
	if v == nil || v.IntercomSlot == nil || *v.IntercomSlot != noIntercomSlot {
		t.Fatalf("a non-numeric slot must mean no intercom, got %+v", v)
	}
}

// TestVehicleDescriptorWithoutVelocity: the velocity field is optional upstream
// (split.size() > 3), and we ignore it either way — TBDSpeak does not extrapolate
// positions between updates.
func TestVehicleDescriptorWithoutVelocity(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tMe~")
	s.dispatch(posCmdVehicle("Me", true, false,
		"2:390"+vehicleFieldSep+"0.6"+vehicleFieldSep+"2"))

	v := s.buildStateNow().Self.Vehicle
	if v == nil || v.IntercomSlot == nil || *v.IntercomSlot != 2 {
		t.Fatalf("three fields are enough: %+v", v)
	}
}

// TestIntercomSettingsDefaults: the plugin's own defaults apply until SETCFG
// arrives (ts/src/settings.hpp:11-31), so a mission that never sends them still
// gets a working intercom.
func TestIntercomSettingsDefaults(t *testing.T) {
	ic := s0Intercom(NewSession())
	if ic.Enabled == nil || !*ic.Enabled {
		t.Fatalf("intercom defaults to enabled, got %+v", ic)
	}
	if ic.Volume != defaultIntercomVolume || ic.Ducking != defaultIntercomDucking {
		t.Fatalf("intercom = %+v, want volume %v ducking %v",
			ic, defaultIntercomVolume, defaultIntercomDucking)
	}
}

func TestIntercomSettingsFromSetCfg(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tintercomVolume\t0.45\tSCALAR~")
	s.dispatch("SETCFG\tintercomDucking\t0.8\tSCALAR~")
	s.dispatch("SETCFG\tintercomEnabled\tfalse\tBOOL~")

	ic := s0Intercom(s)
	if ic.Volume != 0.45 || ic.Ducking != 0.8 {
		t.Fatalf("intercom = %+v, want volume 0.45 ducking 0.8", ic)
	}
	if ic.Enabled == nil || *ic.Enabled {
		t.Fatalf("intercomEnabled=false must reach the client: %+v", ic)
	}
}

// TestHeadsetLoweredScalesIntercomVolume pins the ×0.1 at plugin.cpp:713-715.
// Resolving it here rather than on the client keeps TFAR's arithmetic behind the
// bridge, as speakerAudibleRange already does for the speaker curve.
func TestHeadsetLoweredScalesIntercomVolume(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tintercomVolume\t0.2\tSCALAR~")
	s.dispatch("SETCFG\theadsetLowered\ttrue\tBOOL~")

	if ic := s0Intercom(s); math.Abs(ic.Volume-0.02) > 1e-9 {
		t.Fatalf("Volume = %v, want 0.2 x 0.1", ic.Volume)
	}
}

// TestHeadsetLoweredQuietensEveryRadio pins the other half of TFAR's lowered
// headset (plugin.cpp:626-629): the radios in it go down ×0.1 with the
// intercom, rather than staying at full level while only the crew went quiet.
func TestHeadsetLoweredQuietensEveryRadio(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"50.0A|7|both\"]\t[\"30.5|9|left\"]\ttrue\t20\tMe~")
	up := s.buildStateNow().Radios
	s.dispatch("SETCFG\theadsetLowered\ttrue\tBOOL~")
	down := s.buildStateNow().Radios
	if len(up) != 2 || len(down) != 2 {
		t.Fatalf("radios = %+v then %+v, want two each", up, down)
	}
	for i := range up {
		if want := up[i].Volume * 0.1; math.Abs(down[i].Volume-want) > 1e-12 {
			t.Errorf("%s: volume %v with the headset lowered, want %v", up[i].Frequency, down[i].Volume, want)
		}
	}
	s.dispatch("SETCFG\theadsetLowered\tfalse\tBOOL~")
	if again := s.buildStateNow().Radios; again[0].Volume != up[0].Volume {
		t.Fatalf("headset raised: volume %v, want %v back", again[0].Volume, up[0].Volume)
	}
}

// TestIntercomSettingsSurviveMissionEnd: TFAR's settings live in the plugin, not
// in the mission, so resetMission deliberately leaves s.config alone.
func TestIntercomSettingsSurviveMissionEnd(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tintercomVolume\t0.5\tSCALAR~")
	s.dispatch("MISSIONEND~")
	if ic := s0Intercom(s); ic.Volume != 0.5 {
		t.Fatalf("intercom settings must outlive a mission: %+v", ic)
	}
}

// s0Intercom is the intercom block of a freshly built state payload.
func s0Intercom(s *Session) intercomData {
	ic := s.buildStateNow().Intercom
	if ic == nil {
		return intercomData{}
	}
	return *ic
}

// --- Propagation: terrain and object interception ---

// TestPOSCarriesTheInterceptionPair pins POS fields 9 and 11, the two inputs to
// the whole propagation model, and the cutoff the bridge resolves from field 11.
func TestPOSCarriesTheInterceptionPair(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf~")
	s.dispatch(posCmdFull("Alpha", true, false, noVehicle, 120, 0))
	s.dispatch(posCmdFull("Bravo", true, false, noVehicle, 0, 2))

	gs := s.buildStateNow()
	a, ok := playerByName(gs, "Alpha")
	if !ok || a.TerrainInterception != 120 || a.ObjectInterception != 0 {
		t.Fatalf("Alpha = %+v, want terrain 120 and no objects", a)
	}
	if a.OcclusionCutoffHz != 0 {
		t.Fatalf("Alpha cutoff = %v, want 0: a clear line of sight must not filter",
			a.OcclusionCutoffHz)
	}
	b, ok := playerByName(gs, "Bravo")
	if !ok || b.TerrainInterception != 0 || b.ObjectInterception != 2 {
		t.Fatalf("Bravo = %+v, want no terrain and 2 objects", b)
	}
	// 2000 - 2*400, the default strength.
	if b.OcclusionCutoffHz != 1200 {
		t.Fatalf("Bravo cutoff = %v, want 1200", b.OcclusionCutoffHz)
	}
}

// TestPOSWithoutTheInterceptionTailIsClear pins the defensive read: TFAR sends
// 14 fields, but a trimmed or older message must not be taken as "fully
// obstructed".
func TestPOSWithoutTheInterceptionTailIsClear(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf~")
	// Cut the command off right after voiceVolume (field 10).
	s.dispatch("POS\tAlpha\t[10,20,0]\t[0,1,0]\ttrue\ttrue\ttrue\t0\tno\t0\t1~")

	p, ok := playerByName(s.buildStateNow(), "Alpha")
	if !ok {
		t.Fatal("Alpha missing from state")
	}
	if p.TerrainInterception != 0 || p.ObjectInterception != 0 || p.OcclusionCutoffHz != 0 {
		t.Fatalf("short POS = %+v, want a clear line of sight", p)
	}
}

// TestOcclusionCutoffCurve pins clientData.cpp:53-76: 2000 - min(count,5)*strength,
// with the count clamped at five and the result kept positive.
func TestOcclusionCutoffCurve(t *testing.T) {
	for _, tc := range []struct {
		count int
		want  float64
	}{
		{0, 0},    // clear line of sight: no filter at all
		{1, 1600}, // 2000 - 400
		{3, 800},  // 2000 - 1200
		{4, 400},
		// At five the upstream arithmetic reaches exactly 0 Hz, which is
		// degenerate rather than silent, so the floor takes over.
		{5, occlusionFloorHz},
		// Past five the count is clamped, so it stops getting narrower.
		{9, occlusionFloorHz},
	} {
		if got := occlusionCutoff(tc.count, defaultObjectStrength); got != tc.want {
			t.Errorf("occlusionCutoff(%d) = %v, want %v", tc.count, got, tc.want)
		}
	}
}

// TestObjectInterceptionStrengthIsRead pins the SETCFG key: a mission that turns
// the strength down must get a wider filter, not the default one.
func TestObjectInterceptionStrengthIsRead(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tobjectInterceptionStrength\t200\tSCALAR~")
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf~")
	s.dispatch(posCmdFull("Alpha", true, false, noVehicle, 0, 2))

	p, _ := playerByName(s.buildStateNow(), "Alpha")
	if p.OcclusionCutoffHz != 1600 { // 2000 - 2*200
		t.Fatalf("cutoff = %v, want 1600 at strength 200", p.OcclusionCutoffHz)
	}
}

// TestFREQCarriesTheTerrainCoefficients pins fields 7 and 9 of the FREQ tail,
// parsed on TFAR's side at task_force_radio.hpp:65-70.
func TestFREQCarriesTheTerrainCoefficients(t *testing.T) {
	s := NewSession()
	// waves(6) coef(7) globalVolume(8) recvMult(9) speakerDistance(10)
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t9.5\t1\t1.5\t25~")

	gs := s.buildStateNow()
	if gs.Propagation == nil {
		t.Fatal("no propagation block in the payload")
	}
	if gs.Propagation.TerrainCoefficient != 9.5 {
		t.Errorf("terrain coefficient = %v, want 9.5", gs.Propagation.TerrainCoefficient)
	}
	if gs.Propagation.ReceivingDistanceMult != 1.5 {
		t.Errorf("receiving distance mult = %v, want 1.5", gs.Propagation.ReceivingDistanceMult)
	}
}

// TestFREQWithoutTheTailKeepsTFARDefaults pins the fallback. A short FREQ is
// normal — the addon only sends the tail when it has the values — and must leave
// the model behaving exactly like stock TFAR.
func TestFREQWithoutTheTailKeepsTFARDefaults(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf~")

	gs := s.buildStateNow()
	if gs.Propagation.TerrainCoefficient != defaultTerrainCoef {
		t.Errorf("terrain coefficient = %v, want the default %v",
			gs.Propagation.TerrainCoefficient, defaultTerrainCoef)
	}
	if gs.Propagation.ReceivingDistanceMult != defaultRecvDistMult {
		t.Errorf("recv mult = %v, want the default %v",
			gs.Propagation.ReceivingDistanceMult, defaultRecvDistMult)
	}
}

// TestResetMissionRestoresPropagationDefaults pins why resetMission does not
// simply zero these: a coefficient of 0 is a legitimate mission setting meaning
// "terrain does not attenuate", so it cannot double as "not yet told".
func TestResetMissionRestoresPropagationDefaults(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t9.5\t1\t1.5\t25~")
	s.resetMission()

	gs := s.buildStateNow()
	if gs.Propagation.TerrainCoefficient != defaultTerrainCoef {
		t.Fatalf("after resetMission coefficient = %v, want the default %v",
			gs.Propagation.TerrainCoefficient, defaultTerrainCoef)
	}
}

// TestFREQCarriesTheHearingCapability pins FREQ field 8, tf_globalVolume. ACE
// drives it from earplugs, hearing protection, unconsciousness and blast deafness
// (ace_hearing_fnc_updateVolume → ace_common_fnc_setHearingCapability), and TFAR
// documents it as a public API variable other mods may write too.
func TestFREQCarriesTheHearingCapability(t *testing.T) {
	s := NewSession()
	// waves(6) coef(7) globalVolume(8) recvMult(9) speakerDistance(10)
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t0.5\t1\t20~")

	gs := s.buildStateNow()
	if gs.Self.HearingVolume == nil {
		t.Fatal("hearing volume missing from the payload")
	}
	if *gs.Self.HearingVolume != 0.5 {
		t.Errorf("hearing volume = %v, want 0.5", *gs.Self.HearingVolume)
	}
}

// TestFullHearingIsOmitted keeps the common case off the wire: nearly every
// player, nearly all the time, hears normally.
func TestFullHearingIsOmitted(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t1\t1\t20~")

	if hv := s.buildStateNow().Self.HearingVolume; hv != nil {
		t.Fatalf("hearing volume = %v, want it omitted at full hearing", *hv)
	}
}

// TestTotalDeafnessSurvivesTheWire is the reason the field is a pointer. Zero is a
// legitimate value — a mission calling setHearingCapability with 0 means it — so
// it must reach the client as an explicit zero rather than being dropped by
// omitempty or defaulted back to full hearing.
func TestTotalDeafnessSurvivesTheWire(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t0\t1\t20~")

	gs := s.buildStateNow()
	if gs.Self.HearingVolume == nil {
		t.Fatal("total deafness was dropped from the payload")
	}
	if *gs.Self.HearingVolume != 0 {
		t.Fatalf("hearing volume = %v, want 0", *gs.Self.HearingVolume)
	}
	body, err := json.Marshal(gs.Self)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"hearingVolume":0`) {
		t.Fatalf("encoded self = %s, want an explicit zero", body)
	}
}

// TestHearingCapabilityIsNotClamped follows upstream, which applies whatever it
// is handed (plugin.cpp:731). ACE never exceeds 1, but a mission is entitled to.
func TestHearingCapabilityIsNotClamped(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t1.5\t1\t20~")

	if hv := s.buildStateNow().Self.HearingVolume; hv == nil || *hv != 1.5 {
		t.Fatalf("hearing volume = %v, want 1.5 passed through", hv)
	}
}

// TestFreshStateHearsNormally is the trap this field sets: unlike every other
// number in Session, its zero value is meaningful — and means silence. A missing
// initialiser would mute everyone until the first FREQ, up to ~2 s into a mission.
func TestFreshStateHearsNormally(t *testing.T) {
	if got := NewSession().hearingVolume; got != 1 {
		t.Fatalf("fresh hearingVolume = %v, want 1 — 0 would be stone deaf", got)
	}
	// And the same after a mission ends, so unconsciousness cannot follow the
	// player into the next one.
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t0.2\t1\t20~")
	s.resetMission()
	if got := s.hearingVolume; got != 1 {
		t.Fatalf("hearingVolume after resetMission = %v, want 1", got)
	}
}

// TestFREQWithoutTheTailHearsNormally covers the short-FREQ case for field 8.
func TestFREQWithoutTheTailHearsNormally(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf\t0.3\t7\t0.2\t1\t20~")
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tSelf~")

	if hv := s.buildStateNow().Self.HearingVolume; hv != nil {
		t.Fatalf("hearing volume = %v, want the default restored", *hv)
	}
}

// posCmdVoice is posCmd with an explicit field 10 — tf_voiceVolume — so the
// field can be driven as a raw string, including values that do not parse.
func posCmdVoice(name, voiceVolume string) string {
	return "POS\t" + name + "\t[10,20,0]\t[0,1,0]\ttrue\ttrue\ttrue\t0\t" +
		noVehicle + "\t0\t" + voiceVolume + "\t0\tfalse\tfalse~"
}

// TestVoiceVolumeZeroSurvivesTheWire is TestTotalDeafnessSurvivesTheWire's twin
// for POS field 10. tf_voiceVolume is a public TFAR API variable and 0 is how a
// mod or a mission takes a unit's voice away without killing them — so, like the
// hearing capability, it must reach the client as an explicit zero rather than
// being rounded up to unity as "not supplied".
//
// The regression: an ACE-unconscious player heard at full volume by anyone
// standing over the body.
func TestVoiceVolumeZeroSurvivesTheWire(t *testing.T) {
	s := NewSession()
	s.dispatch(posCmdVoice("Alpha", "0"))

	p, ok := playerByName(s.buildStateNow(), "Alpha")
	if !ok {
		t.Fatal("Alpha missing from the payload")
	}
	if p.VoiceVolume == nil {
		t.Fatal("a muted voice was dropped from the payload")
	}
	if *p.VoiceVolume != 0 {
		t.Fatalf("voice volume = %v, want 0", *p.VoiceVolume)
	}
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"voiceVolume":0`) {
		t.Fatalf("encoded player = %s, want an explicit zero", body)
	}
}

// TestUnmodifiedVoiceIsOmitted keeps the common case off the wire, as the hearing
// capability does: nearly every unit speaks normally for the whole mission.
func TestUnmodifiedVoiceIsOmitted(t *testing.T) {
	s := NewSession()
	s.dispatch(posCmdVoice("Alpha", "1"))

	p, _ := playerByName(s.buildStateNow(), "Alpha")
	if p.VoiceVolume != nil {
		t.Fatalf("voice volume = %v, want it omitted at unity", *p.VoiceVolume)
	}
}

// TestUnreadableVoiceVolumeIsUnity bounds the change: only an explicit,
// non-negative number is honoured. An absent, garbled or negative field is not a
// mute and must not become one.
func TestUnreadableVoiceVolumeIsUnity(t *testing.T) {
	for _, raw := range []string{"", "  ", "any", "-1"} {
		s := NewSession()
		s.dispatch(posCmdVoice("Alpha", raw))
		p, ok := playerByName(s.buildStateNow(), "Alpha")
		if !ok {
			t.Fatalf("field 10 = %q: Alpha missing from the payload", raw)
		}
		if p.VoiceVolume != nil {
			t.Errorf("field 10 = %q: voice volume = %v, want unity (omitted)",
				raw, *p.VoiceVolume)
		}
	}
}

// TestVoiceVolumeIsPerUnit: the mute belongs to the unit POS named, not to
// everyone in the payload.
func TestVoiceVolumeIsPerUnit(t *testing.T) {
	s := NewSession()
	s.dispatch(posCmdVoice("Alpha", "0"))
	s.dispatch(posCmdVoice("Bravo", "1"))

	gs := s.buildStateNow()
	a, _ := playerByName(gs, "Alpha")
	b, _ := playerByName(gs, "Bravo")
	if a.VoiceVolume == nil || *a.VoiceVolume != 0 {
		t.Errorf("Alpha voice volume = %v, want 0", a.VoiceVolume)
	}
	if b.VoiceVolume != nil {
		t.Errorf("Bravo voice volume = %v, want unity", *b.VoiceVolume)
	}
}

// TestFreshUnitSpeaksNormally is the trap voiceVolume shares with hearingVolume:
// its zero value means silence, so a unit built anywhere but handlePOS would be
// born muted. newUnit is what stops that.
func TestFreshUnitSpeaksNormally(t *testing.T) {
	if got := newUnit().voiceVolume; got != 1 {
		t.Fatalf("fresh unit voiceVolume = %v, want 1 — 0 would be mute", got)
	}
}

// posCmdEnemy is posCmd with POS field 13 (_isEnemy) set. The addon only
// evaluates that field while *we* are spectating and sends false otherwise
// (fnc_preparePositionCoordinates.sqf:92-95).
func posCmdEnemy(name string, canSpeak, spectator, enemy bool) string {
	return "POS\t" + name + "\t[10,20,0]\t[0,1,0]\t" + boolStr(canSpeak) +
		"\ttrue\ttrue\t0\t" + noVehicle + "\t0\t1\t0\t" +
		boolStr(spectator) + "\t" + boolStr(enemy) + "~"
}

func s0Spectator(s *Session) spectatorData {
	sp := s.buildStateNow().Spectator
	if sp == nil {
		return spectatorData{}
	}
	return *sp
}

// TestSpectatorSettingsDefaults: TFAR's own defaults apply until SETCFG arrives
// (ts/src/settings.hpp:20-31), and they hear everyone — so a mission that never
// sends them behaves exactly as before the settings existed.
func TestSpectatorSettingsDefaults(t *testing.T) {
	sp := s0Spectator(NewSession())
	if sp.MuteOthers {
		t.Errorf("muteSpectators defaults to false, got %+v", sp)
	}
	if sp.HearFriendlies == nil || !*sp.HearFriendlies {
		t.Errorf("spectatorCanHearFriendlies defaults to true, got %+v", sp)
	}
	if sp.HearEnemies == nil || !*sp.HearEnemies {
		t.Errorf("spectatorNotHearEnemies defaults to false (enemies audible), got %+v", sp)
	}
}

// TestSpectatorSettingsFromSetCfg covers the wire keys, including the inversion:
// TFAR sends the negative spectatorNotHearEnemies, and the payload carries the
// positive sense so nothing downstream reasons about a double negative.
func TestSpectatorSettingsFromSetCfg(t *testing.T) {
	s := NewSession()
	s.dispatch("SETCFG\tmuteSpectators\ttrue\tBOOL~")
	s.dispatch("SETCFG\tspectatorCanHearFriendlies\tfalse\tBOOL~")
	s.dispatch("SETCFG\tspectatorNotHearEnemies\ttrue\tBOOL~")

	sp := s0Spectator(s)
	if !sp.MuteOthers {
		t.Errorf("muteSpectators=true must reach the client: %+v", sp)
	}
	if sp.HearFriendlies == nil || *sp.HearFriendlies {
		t.Errorf("spectatorCanHearFriendlies=false must reach the client: %+v", sp)
	}
	if sp.HearEnemies == nil || *sp.HearEnemies {
		t.Errorf("spectatorNotHearEnemies=true must invert to hearEnemies=false: %+v", sp)
	}

	// And the other way round, so the inversion is pinned in both directions.
	s.dispatch("SETCFG\tspectatorNotHearEnemies\tfalse\tBOOL~")
	if sp := s0Spectator(s); sp.HearEnemies == nil || !*sp.HearEnemies {
		t.Errorf("spectatorNotHearEnemies=false means enemies are audible: %+v", sp)
	}
}

// TestPOSCarriesSpectatorAndEnemy pins fields 12 and 13 reaching the payload.
// The spectator flag is deliberately separate from isAlive: TFAR sets it from
// the mission, seconds after a kill or never, and the spectator settings key on
// the real flag — see gamevoice.Self.IsSpectator.
func TestPOSCarriesSpectatorAndEnemy(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmdEnemy("Me", false, true, false))
	s.dispatch(posCmdEnemy("Foe", true, false, true))
	s.dispatch(posCmdEnemy("Friend", true, false, false))

	gs := s.buildStateNow()
	if !gs.Self.IsSpectator {
		t.Errorf("self spectator flag lost: %+v", gs.Self)
	}
	found := map[string]playerData{}
	for _, p := range gs.Players {
		found[p.Nickname] = p
	}
	if p := found["Foe"]; !p.IsEnemy || p.IsSpectator {
		t.Errorf("Foe = %+v, want IsEnemy true and IsSpectator false", p)
	}
	if p := found["Friend"]; p.IsEnemy || p.IsSpectator {
		t.Errorf("Friend = %+v, want neither flag", p)
	}
}

// TestPOSWithoutEnemyField: a trimmed or older POS simply leaves the flag false,
// which is the safe default — it only ever costs a speaker audibility.
func TestPOSWithoutEnemyField(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	// 13 fields: everything up to and including the spectator flag, no enemy.
	s.dispatch("POS\tFoe\t[10,20,0]\t[0,1,0]\ttrue\ttrue\ttrue\t0\t" +
		noVehicle + "\t0\t1\t0\tfalse~")
	for _, p := range s.buildStateNow().Players {
		if p.Nickname == "Foe" && p.IsEnemy {
			t.Errorf("a POS without field 13 must leave IsEnemy false: %+v", p)
		}
	}
}

// TestKilledDoesNotSetSpectator guards the distinction the wire field exists
// for: KILLED is the instant death signal and must not be mistaken for the
// mission's spectator flag, or the spectator settings would bind seconds early.
func TestKilledDoesNotSetSpectator(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch(posCmd("Me", true, false))
	s.dispatch("KILLED\tMe~")
	gs := s.buildStateNow()
	if gs.Self.IsAlive {
		t.Fatal("KILLED must clear isAlive")
	}
	if gs.Self.IsSpectator {
		t.Fatal("KILLED must not set the spectator flag")
	}
}

// TestSpeakersKindFromID pins the classification the half-duplex rule turns on.
// The addon never states a kind, but every producer picks the record id from one
// of two shapes: a short-wave set by its item classname, anything long-range by
// a netID (with the settings name appended for a vehicle seat).
func TestSpeakersKindFromID(t *testing.T) {
	cases := []struct{ id, want string }{
		{"TFAR_anprc152_1", "sw"},           // carried SW: item classname
		{"2:20", "lr"},                      // carried LR: the owner's netID
		{"2:31driver_radio_settings", "lr"}, // vehicle seat: netID + settings
		{"tfar_mr3000_bwmod", "sw"},         // a classname with digits in it
		{"", "sw"},                          // nothing to go on: assume SW
	}
	for _, c := range cases {
		if got := speakerKindOf(c.id); got != c.want {
			t.Errorf("speakerKindOf(%q) = %q, want %q", c.id, got, c.want)
		}
	}
}

// TestSpeakersKindOnTheWire: the kind has to survive onto the payload, or the
// client cannot tell the radio a talker is keying from their others.
func TestSpeakersKindOnTheWire(t *testing.T) {
	s := NewSession()
	s.units["Alice"] = unitAt(vec3{0, 0, 5})
	s.dispatch("SPEAKERS\t" +
		carriedRec("2:20", "50.0A", "Alice", "10", "5") +
		"\x0b" + carriedRec("TFAR_anprc152_1", "50.0A", "Alice", "10", "5") + "~")
	gs := s.buildStateNow()
	if len(gs.SpeakerRadios) != 2 {
		t.Fatalf("want both of Alice's speakers, got %+v", gs.SpeakerRadios)
	}
	kinds := map[string]string{}
	for _, sp := range gs.SpeakerRadios {
		kinds[sp.Kind] = sp.ID
	}
	if len(kinds) != 2 || kinds["lr"] == "" || kinds["sw"] == "" {
		t.Fatalf("want one lr and one sw, got %+v", gs.SpeakerRadios)
	}
}

// TestRadioClassAndSubtypeReachThePayload covers the two fields the client uses
// to theme a radio's squelch. The classname rides on every FREQ token; the
// subtype only ever appears on a TANGENT, so it is not known until the radio is
// first keyed — and must stick afterwards, because FREQ rebuilds the radio list
// every couple of seconds and would otherwise drop it again.
func TestRadioClassAndSubtypeReachThePayload(t *testing.T) {
	s := NewSession()
	const freq = "FREQ\t[\"67|6|0|tf_anprc152\"]\t[\"70|6|0|tf_anprc155\"]\ttrue\t20\tMe~"
	s.dispatch(freq)

	sw := radioByKind(t, s.buildStateNow().Radios, "sw")
	if sw.Class != "tf_anprc152" {
		t.Fatalf("class = %q, want the FREQ token's classname", sw.Class)
	}
	if sw.Subtype != "" {
		t.Fatalf("subtype = %q, want empty until a tangent names one", sw.Subtype)
	}

	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")
	if got := radioByKind(t, s.buildStateNow().Radios, "sw"); got.Subtype != "digital" {
		t.Fatalf("subtype = %q, want the tangent's", got.Subtype)
	}

	// Released, and the radio list rebuilt from scratch: the subtype has to
	// survive both.
	s.dispatch("TANGENT\tRELEASED\t67\t3000\tdigital\ttf_anprc152~")
	s.dispatch(freq)
	if got := radioByKind(t, s.buildStateNow().Radios, "sw"); got.Subtype != "digital" {
		t.Fatalf("subtype after a FREQ rebuild = %q, want it remembered", got.Subtype)
	}
	// And it is keyed by classname, so it did not leak onto the other set.
	if lr := radioByKind(t, s.buildStateNow().Radios, "lr"); lr.Subtype != "" {
		t.Fatalf("lr subtype = %q, want the short-wave's subtype kept off it", lr.Subtype)
	}
}

// TestShortFreqTokenLeavesTheClassEmpty: radioID substitutes "radio" for a
// missing classname so ids stay well-formed, but the payload field must stay
// empty — the client's squelch lookup treats "" as "fall through to the
// subtype", and a placeholder would instead match nothing and stop there.
func TestShortFreqTokenLeavesTheClassEmpty(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0\"]\t[]\ttrue\t20\tMe~")
	sw := radioByKind(t, s.buildStateNow().Radios, "sw")
	if sw.Class != "" {
		t.Fatalf("class = %q, want empty for a token that carries none", sw.Class)
	}
	if sw.ID == "" {
		t.Fatalf("id = %q, want radioID's placeholder to still produce one", sw.ID)
	}
}

// TestSynthesizedTransmitRadioCarriesItsModel: a tangent that matches no
// enumerated radio still gets a payload entry, and it has to be themed too —
// this is the path a player takes when their radio is silenced or the FREQ
// report has not caught up.
func TestSynthesizedTransmitRadioCarriesItsModel(t *testing.T) {
	s := NewSession()
	// Alive, with nothing enumerated: buildState only attributes tangents for a
	// living player, and the empty lists are what leaves the tangent unmatched.
	s.dispatch("FREQ\t[]\t[]\ttrue\t20\tMe~")
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tdigital\ttf_anprc152~")
	radios := s.buildStateNow().Radios
	if len(radios) != 1 {
		t.Fatalf("radios = %+v, want one synthesized transmit-only radio", radios)
	}
	if radios[0].Class != "tf_anprc152" || radios[0].Subtype != "digital" {
		t.Fatalf("radio = %+v, want the tangent's class and subtype", radios[0])
	}
}

// TestMissionEndForgetsSubtypes: the next mission may put the player in
// different radios, and a stale classname → subtype entry would theme one of
// them wrongly until it was first keyed.
func TestMissionEndForgetsSubtypes(t *testing.T) {
	s := NewSession()
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tairborne\ttf_anprc152~")
	s.resetMission()
	s.dispatch("FREQ\t[\"67|6|0|tf_anprc152\"]\t[]\ttrue\t20\tMe~")
	if got := radioByKind(t, s.buildStateNow().Radios, "sw"); got.Subtype != "" {
		t.Fatalf("subtype = %q, want it cleared with the mission", got.Subtype)
	}
}

// TS_INFO SERVERUID and CHANNELID are answered from the live connection, so
// TFAR_fnc_getTeamSpeakServerUID and its channel sibling get real values; a
// session with nothing to answer from still returns "" rather than guessing.
func TestTSInfoAnswersServerUIDAndChannelID(t *testing.T) {
	s := NewSession()
	if got := s.dispatch("TS_INFO\tSERVERUID"); got != "" {
		t.Fatalf("SERVERUID with no answers = %q", got)
	}
	s.SetAnswers(fakeAnswers{server: "A Server", serverUID: "ab12", channelID: "7"})
	if got := s.dispatch("TS_INFO\tSERVERUID"); got != "ab12" {
		t.Errorf("SERVERUID = %q, want ab12", got)
	}
	if got := s.dispatch("TS_INFO\tCHANNELID"); got != "7" {
		t.Errorf("CHANNELID = %q, want 7", got)
	}
}

// An aircraft set reaches 40 km once a tangent has named it airborne; until
// then it has the short-wave default, because the subtype only ever travels
// on a TANGENT.
func TestAirborneRadioReachesFortyKilometres(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"67|6|0|tf_anarc210\"]\t[]\ttrue\t20\tMe~")
	if got := radioByKind(t, s.buildStateNow().Radios, "sw"); got.Range != gamevoice.DefaultRange("sw") {
		t.Fatalf("range before any tangent = %v, want the short-wave default", got.Range)
	}
	s.dispatch("TANGENT\tPRESSED\t67\t3000\tairborne\ttf_anarc210~")
	s.dispatch("TANGENT\tRELEASED\t67\t3000\tairborne\ttf_anarc210~")
	if got := radioByKind(t, s.buildStateNow().Radios, "sw"); got.Range != gamevoice.AirborneRange {
		t.Fatalf("range after an airborne tangent = %v, want %v", got.Range, gamevoice.AirborneRange)
	}
}

// full_duplex reaches the state as TFAR means it: off unless the mission
// turns it on, and never left to the model's own default.
func TestFullDuplexFollowsTheMissionSetting(t *testing.T) {
	s := NewSession()
	if fd := s.buildStateNow().Self.FullDuplex; fd == nil || *fd {
		t.Fatalf("unset full_duplex gave %v, want half duplex", fd)
	}
	s.dispatch("SETCFG\tfull_duplex\ttrue\tBOOL~")
	if fd := s.buildStateNow().Self.FullDuplex; fd == nil || !*fd {
		t.Fatalf("full_duplex true gave %v", fd)
	}
	s.dispatch("SETCFG\tfull_duplex\tfalse\tBOOL~")
	if fd := s.buildStateNow().Self.FullDuplex; fd == nil || *fd {
		t.Fatalf("full_duplex false gave %v", fd)
	}
}

// The receiving digit is real: a unit whose transmission arrives over one of
// our radios reads as receiving, which is what TFAR_isReceiving and
// ai_hearing's fnc_OnRadioReceive act on.
func TestIsSpeakingReportsReceiving(t *testing.T) {
	s := NewSession()
	s.setSpeaking([]string{"Alpha", "Bravo"})
	s.setReceiving([]string{"Bravo", "Charlie"})
	if got := s.dispatch("IS_SPEAKING_BULK\tAlpha\tBravo\tCharlie\tDelta"); got != "10\t11\t01\t00\t" {
		t.Fatalf("IS_SPEAKING_BULK = %q", got)
	}
	if got := s.dispatch("IS_SPEAKING\tBravo"); got != "11" {
		t.Fatalf("IS_SPEAKING Bravo = %q, want 11", got)
	}
	s.resetMission()
	if got := s.dispatch("IS_SPEAKING\tBravo"); got != "00" {
		t.Fatalf("after the mission ended Bravo = %q, want 00", got)
	}
}

// POS fields 5, 6 and 7 are what the player can use; they reach the state as
// the listener's own usability, and gate what they may key.
func TestRadioUsabilityReachesTheState(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|6|0|tf_anprc152\"]\t[\"40.0|6|0|tf_rt1523g\"]\ttrue\t20\tMe\t0.5~")
	if fd := s.buildStateNow().Self.CanUseShortWave; fd != nil {
		t.Fatalf("usability before any POS = %v, want unset", *fd)
	}
	// Submerged: cannot use the short-wave or long-range set, can use a diver one.
	s.dispatch("POS\tMe\t[0,0,-4]\t90\tfalse\tfalse\tfalse\ttrue\tno\t0\t1\t0\tfalse\tfalse~")
	gs := s.buildStateNow()
	if gs.Self.CanUseShortWave == nil || *gs.Self.CanUseShortWave || gs.Self.CanUseLongRange == nil || *gs.Self.CanUseLongRange ||
		gs.Self.CanUseDiver == nil || !*gs.Self.CanUseDiver {
		t.Fatalf("usability: sw %v lr %v dd %v", gs.Self.CanUseShortWave, gs.Self.CanUseLongRange, gs.Self.CanUseDiver)
	}
	if gs.Propagation == nil || gs.Propagation.WavesLevel != 0.5 {
		t.Fatalf("waves did not reach the state: %+v", gs.Propagation)
	}
	// Keying the long-range set while unable to use it transmits nothing.
	s.dispatch("TANGENT_LR\tPRESSED\t40.0\t20000\tdigital_lr\ttf_rt1523g~")
	for _, r := range s.buildStateNow().Radios {
		if r.PTT {
			t.Fatalf("a long-range set keyed under water transmits: %+v", r)
		}
	}
	s.dispatch("TANGENT_LR\tRELEASED\t40.0\t20000\tdigital_lr\ttf_rt1523g~")
	// Keying the short-wave set under water goes out on the diver band.
	s.dispatch("TANGENT\tPRESSED\t52.1\t3000\tdigital\ttf_anprc152~")
	var keyed []gamevoice.Radio
	for _, r := range s.buildStateNow().Radios {
		if r.PTT {
			keyed = append(keyed, r)
		}
	}
	if len(keyed) != 1 || keyed[0].Kind != "dd" {
		t.Fatalf("a short-wave set keyed under water: %+v, want one diver transmission", keyed)
	}
	// Back on the surface the same key is an ordinary short-wave transmission.
	s.dispatch("POS\tMe\t[0,0,1]\t90\ttrue\ttrue\ttrue\ttrue\tno\t0\t1\t0\tfalse\tfalse~")
	for _, r := range s.buildStateNow().Radios {
		if r.PTT && r.Kind != "sw" {
			t.Fatalf("on the surface the key went out as %q", r.Kind)
		}
	}
}

// TANGENT_DD keys a diver radio, which 0.9.12 lists on its own.
func TestTangentDDKeysTheDiverRadio(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION) // settle the dialect
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\t32.0|1|both|r1\ttrue\t20\t9\tMe\t0\t7\t1\t1\t1\t20")
	if dd := radioByKind(t, s.buildStateNow().Radios, "dd"); dd.Frequency != "32.0" {
		t.Fatalf("the diver radio from the legacy FREQ: %+v", dd)
	}
	s.dispatch("TANGENT_DD\tPRESSED\t32.0\t300\tdd")
	var keyed []gamevoice.Radio
	for _, r := range s.buildStateNow().Radios {
		if r.PTT {
			keyed = append(keyed, r)
		}
	}
	if len(keyed) != 1 || keyed[0].Kind != "dd" || keyed[0].Frequency != "32.0" {
		t.Fatalf("TANGENT_DD keyed %+v, want the diver radio", keyed)
	}
}

// TFAR_voiceCone off: nobody is louder in front of their face than behind it.
func TestVoiceConeOffLeavesNobodyFacingAnywhere(t *testing.T) {
	s := NewSession()
	s.dispatch(posCmdVehicle("Me", true, false, "no"))
	s.dispatch(posCmdVehicle("Other", true, false, "no"))
	facing := func() gamevoice.Vec3 { return s.buildStateNow().Players[0].Dir }
	if facing() == (gamevoice.Vec3{}) {
		t.Fatal("the cone must be on until a mission turns it off")
	}
	s.dispatch("SETCFG\tvoiceCone\tfalse\tBOOL~")
	if d := facing(); d != (gamevoice.Vec3{}) {
		t.Fatalf("facing %v with the cone off", d)
	}
	s.dispatch("SETCFG\tvoiceCone\ttrue\tBOOL~")
	if facing() == (gamevoice.Vec3{}) {
		t.Fatal("the cone did not come back")
	}
}

// TFAR_tangentReleaseDelay keeps the radio open after the key is let go.
func TestReleaseDelayKeepsTheRadioOpen(t *testing.T) {
	now := time.Now()
	start := func(delay string) *Session {
		s := NewSession()
		s.Handle("FREQ\t[\"52.1|7|0|TFAR_anprc152_1\"]\t[]\ttrue\t20\tMe~", now)
		s.Handle("SETCFG\ttangentReleaseDelay\t"+delay+"\tSCALAR~", now)
		s.Handle("TANGENT\tPRESSED\t52.1\t5000\tdigital\tTFAR_anprc152_1~", now)
		return s
	}
	open := func(s *Session, at time.Duration) bool {
		for _, r := range s.buildState(now.Add(at)).Radios {
			if r.PTT {
				return true
			}
		}
		return false
	}
	const release = "TANGENT\tRELEASED\t52.1\t5000\tdigital~"
	at := func(ms int) time.Duration { return time.Duration(ms) * time.Millisecond }

	s := start("200")
	s.Handle(release, now.Add(at(1000)))
	s.Handle(release, now.Add(at(1100))) // said twice, counted once
	if !open(s, at(1199)) || open(s, at(1200)) {
		t.Fatal("open for something other than 200 ms after the key came up")
	}

	s = start("200")
	s.Handle(release, now.Add(at(1000)))
	s.Handle("TANGENT\tPRESSED\t52.1\t5000\tdigital\tTFAR_anprc152_1~", now.Add(at(1100)))
	if !open(s, at(5000)) {
		t.Fatal("a press during the delay was cut off by it")
	}

	s = start("200")
	s.Handle(release, now.Add(at(1000)))
	s.Handle("RELEASE_ALL_TANGENTS\tMe~", now.Add(at(1010)))
	if open(s, at(1020)) {
		t.Fatal("RELEASE_ALL_TANGENTS waited for the delay")
	}

	for value, want := range map[string]int{"0": 0, "-5": 0, "rubbish": 0, "NaN": 0, "1e300": 500} {
		s = start(value)
		s.Handle(release, now.Add(at(1000)))
		if want > 0 && !open(s, at(1000+want-1)) || open(s, at(1000+want)) {
			t.Fatalf("a delay of %q is not %d ms", value, want)
		}
	}
}

// A radio playing out loud in a vehicle carries that vehicle, for its hull.
func TestLoudspeakerCarriesItsVehicle(t *testing.T) {
	s := NewSession()
	s.dispatch(posCmdVehicle("Me", true, false, "no"))
	rec := func(id, vehicle string) string {
		return strings.Join([]string{id, "52.1", "", "[1,2,3]", "7", vehicle}, speakerFieldSep)
	}
	s.dispatch("SPEAKERS\t" + strings.Join([]string{rec("1:1", vehicleRec("2:70", "0.7", -1)), rec("1:2", "no"), rec("1:3", "rubbish")}, speakerRecordSep) + "~")
	got := s.buildStateNow().SpeakerRadios
	if len(got) != 3 || got[0].Vehicle == nil || got[0].Vehicle.ID != "2:70" || got[0].Vehicle.Isolation != 0.7 {
		t.Fatalf("speakers = %+v", got)
	}
	if got[1].Vehicle != nil || got[2].Vehicle != nil {
		t.Fatalf("a radio on the ground is in a vehicle: %+v", got[1:])
	}
}
