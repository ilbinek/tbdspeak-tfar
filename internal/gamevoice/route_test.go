package gamevoice

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// The invariant
// ---------------------------------------------------------------------------

// routeUnit is one player in a synthetic world, holding everything both models
// need: Hear reads it from the listener's and the speaker's side, and routed is
// what the server would have of it.
type routeUnit struct {
	session   uint32
	nick      string
	pos       Vec3
	alive     bool
	speakDist float64
	radios    []Radio
	vehicle   *Vehicle
	// hasGame is whether the *server* has fresh state for this unit — not
	// whether the unit exists. A player whose client is too old to report
	// position, or whose game has just quit, is still standing in everyone
	// else's world and is still rendered by their clients; the server simply
	// cannot judge them. So this is deliberately invisible to self() and
	// player() and shows up only in routed(), which is what forces the server's
	// fallback rule to carry the invariant on its own.
	hasGame bool
	// terrain and objects exist to prove the router may ignore them. Both are
	// subtractive, so a non-zero value can only make Hear quieter.
	terrain float64
	objects int
}

func (u routeUnit) self() Self {
	return Self{
		Nickname:      u.nick,
		Pos:           u.pos,
		IsAlive:       u.alive,
		SpeakDistance: u.speakDist,
		Vehicle:       u.vehicle,
	}
}

// player is u as the listener's game reports them. terrain/objects belong to
// the *path* rather than to the speaker, but every listener in these worlds
// measures the same value, which is enough to prove the router may skip them.
func (u routeUnit) player() Player {
	tx, kinds, _ := u.transmitting()
	txKinds := make(map[string]string, len(tx))
	for i, f := range tx {
		txKinds[f] = kinds[i]
	}
	return Player{
		Nickname:            u.nick,
		Pos:                 u.pos,
		IsAlive:             u.alive,
		SpeakDistance:       u.speakDist,
		TxFrequencies:       tx,
		TxKinds:             txKinds,
		Vehicle:             u.vehicle,
		TerrainInterception: u.terrain,
		ObjectInterception:  u.objects,
	}
}

// transmitting mirrors the client's radioFreqs: the keyed frequencies with the
// kind and range of the radio sending on each.
func (u routeUnit) transmitting() (freqs, kinds []string, ranges []float64) {
	for _, rd := range u.radios {
		if rd.Frequency == "" || !rd.PTT || slices.Contains(freqs, rd.Frequency) {
			continue
		}
		freqs = append(freqs, rd.Frequency)
		kinds = append(kinds, rd.Kind)
		ranges = append(ranges, rd.Range)
	}
	return freqs, kinds, ranges
}

func (u routeUnit) txRanges() map[string]float64 {
	freqs, _, ranges := u.transmitting()
	m := map[string]float64{}
	for i, f := range freqs {
		m[f] = ranges[i]
	}
	return m
}

// routed is one player as the server has them. Without a fresh route it cannot
// judge them.
type routed struct {
	session uint32
	fresh   bool
	Route
}

// routed is the unit's route as the server has it. margin is what it allows
// around a loudspeaker.
func (u routeUnit) routed(speakers []SpeakerRadio, scale, margin float64) routed {
	r, ok := routeFor(u.self(), u.radios, speakers, scale, margin)
	p := routed{session: u.session, fresh: ok && u.hasGame, Route: r}
	if !u.hasGame {
		// A session the server cannot judge, modelled the way it actually goes
		// wrong: the last route it received is still sitting there, but it is
		// old enough for the player to be anywhere, and on other radios.
		// Copying the true one would let the ordinary rules rescue the pair, so
		// the fallback would never be what carries it.
		p.Pos = Vec3{u.pos[0] + 9e5, u.pos[1] - 9e5, u.pos[2]}
		p.Hears, p.Speaks = nil, nil
	}
	return p
}

// byTheRule is who gets whose voice, by the one rule the server has: inside the
// speaker's radius, give or take the margin, or on a topic they speak on; and
// whom it cannot judge hears and reaches everyone.
func byTheRule(peers []routed, margin float64) map[uint32][]uint32 {
	out := map[uint32][]uint32{}
	for _, s := range peers {
		var to []uint32
		for _, l := range peers {
			if l.session != s.session && (!s.fresh || !l.fresh || distance(s.Pos, l.Pos) <= s.Radius+margin ||
				slices.ContainsFunc(s.Speaks, func(topic string) bool { return slices.Contains(l.Hears, topic) })) {
				to = append(to, l.session)
			}
		}
		out[s.session] = to
	}
	return out
}

// audible reports whether Hear produced any path the listener would actually
// play. This is the set the router must not cull.
func audible(rc Reception) bool {
	if rc.DirectGain > 0 || rc.Intercom != nil {
		return true
	}
	for _, r := range rc.Radios {
		if r.Volume > 0 {
			return true
		}
	}
	for _, s := range rc.Speakers {
		if s.Gain > 0 {
			return true
		}
	}
	return false
}

// routeFreqs is deliberately tiny so that random radios collide on nets often
// enough to exercise the frequency path.
var routeFreqs = []string{"50.0", "51.0", "52.0", "53.0"}

var routeKinds = []string{KindSW, KindLR, KindDD}

// randomWorld builds a synthetic mission. The parameters are tuned so that a
// meaningful share of pairs come out audible on each path — a world where
// nothing is ever heard would satisfy the invariant trivially and prove nothing.
// TestPropertyWorldsAreAudible pins that.
func randomWorld(rng *rand.Rand) (units []routeUnit, speakers []SpeakerRadio, antennas []Antenna, scale float64) {
	n := 4 + rng.Intn(9)
	// A 150 m box against speak ranges of 5-60 m puts plenty of pairs on both
	// sides of the direct cutoff.
	const extent = 150.0
	for i := 0; i < n; i++ {
		u := routeUnit{
			session: uint32(i + 1),
			nick:    fmt.Sprintf("u%d", i),
			pos:     Vec3{rng.Float64() * extent, rng.Float64() * extent, rng.Float64() * 5},
			alive:   rng.Intn(6) != 0, // ~1 in 6 dead, so spectator pairs occur
			// ~1 in 8 invisible to the server but not to anyone's game: the
			// case only the fallback rule can rescue.
			hasGame: rng.Intn(8) != 0,
			// TFAR's three voice modes, plus 0 to exercise the default.
			speakDist: []float64{0, 5, 20, 60}[rng.Intn(4)],
		}
		for r := rng.Intn(3); r > 0; r-- {
			u.radios = append(u.radios, Radio{
				ID:        fmt.Sprintf("u%d-r%d", i, r),
				Kind:      routeKinds[rng.Intn(len(routeKinds))],
				Frequency: routeFreqs[rng.Intn(len(routeFreqs))],
				Volume:    5,
				Stereo:    "both",
				// Short ranges on purpose: they make Hear's range cutoff bite,
				// which is precisely the case where the router over-includes.
				Range: []float64{0, 50, 500, 3000}[rng.Intn(4)],
				PTT:   rng.Intn(3) == 0,
			})
		}
		if rng.Intn(3) == 0 {
			slot := rng.Intn(3) - 1 // -1, 0, 1 — 0 is a real channel
			u.vehicle = &Vehicle{
				ID:           fmt.Sprintf("veh%d", rng.Intn(3)),
				Isolation:    []float64{0, 0.1, 0.7, 1.0}[rng.Intn(4)],
				IntercomSlot: &slot,
			}
		}
		if rng.Intn(4) == 0 {
			u.terrain = rng.Float64() * 30
		}
		if rng.Intn(4) == 0 {
			u.objects = rng.Intn(5)
		}
		units = append(units, u)
	}
	for s := rng.Intn(3); s > 0; s-- {
		speakers = append(speakers, SpeakerRadio{
			ID:  fmt.Sprintf("spk%d", s),
			Pos: Vec3{rng.Float64() * extent, rng.Float64() * extent, 1},
			Frequencies: []string{
				routeFreqs[rng.Intn(len(routeFreqs))],
				routeFreqs[rng.Intn(len(routeFreqs))],
			},
			Range: []float64{0, 10, 20, 40}[rng.Intn(4)],
		})
	}
	// Towers are what make a distance test on radio unsafe, so worlds have to
	// contain them.
	for a := rng.Intn(3); a > 0; a-- {
		antennas = append(antennas, Antenna{
			ID:    fmt.Sprintf("ant%d", a),
			Pos:   Vec3{rng.Float64() * extent, rng.Float64() * extent, 30},
			Range: []float64{0, 1000, 50000}[rng.Intn(3)],
		})
	}
	scale = []float64{0, 1, 2.5}[rng.Intn(3)]
	return units, speakers, antennas, scale
}

// TestRoutesAreSupersetOfHear is the invariant this whole feature rests on: if
// Hear renders a path for a pair, the server must have routed that pair.
//
// A failure here is not a test being fussy. It is audio that would vanish on a
// player's machine, intermittently, with nothing in any log — read the header of
// route.go before "fixing" it by loosening the assertion.
//
// It runs at two margins. The default one is the configuration that ships. The
// near-zero one is what gives the test its teeth: the margin is slack for *stale
// positions*, and these worlds have none — both models read the same
// coordinates — so a generous margin hides an off-by-a-lot in the reach
// arithmetic itself. At margin ~0 every distance bound is pinned exactly against
// the cutoffs in directReach and speakerPaths.
func TestRoutesAreSupersetOfHear(t *testing.T) { supersetOfHear(t, byTheRule) }

func supersetOfHear(t *testing.T, server func(peers []routed, margin float64) map[uint32][]uint32) {
	// noMargin is positive because the server reads 0 as its default, and small
	// enough to be nothing against metres.
	const noMargin = 1e-9
	for _, m := range []struct {
		name   string
		margin float64
	}{
		{"default margin", defaultRouteMargin},
		{"no margin", noMargin},
	} {
		t.Run(m.name, func(t *testing.T) {
			for seed := int64(0); seed < 500; seed++ {
				rng := rand.New(rand.NewSource(seed))
				units, speakers, antennas, scale := randomWorld(rng)

				peers := make([]routed, 0, len(units))
				for _, u := range units {
					peers = append(peers, u.routed(speakers, scale, m.margin))
				}
				aud := server(peers, m.margin)
				pr := Propagation{SpeakRangeScale: scale}

				for _, listener := range units {
					for _, speaker := range units {
						if listener.session == speaker.session {
							continue
						}
						rc := Hear(listener.self(), speaker.player(), listener.radios,
							speaker.txRanges(), antennas, speakers, Intercom{}, pr, Spectator{})
						if !audible(rc) {
							continue
						}
						if !slices.Contains(aud[speaker.session], listener.session) {
							t.Fatalf("seed %d: %s hears %s (direct %.4f, radios %d, speakers %d, intercom %v) "+
								"but the router culled the pair\nspeaker: %+v\nlistener: %+v\naudience: %v",
								seed, listener.nick, speaker.nick, rc.DirectGain, len(rc.Radios),
								len(rc.Speakers), rc.Intercom != nil,
								speaker.routed(speakers, scale, m.margin), listener.routed(speakers, scale, m.margin), aud[speaker.session])
						}
					}
				}
			}
		})
	}
}

// TestPropertyWorldsAreAudible guards the guard. If randomWorld drifted into
// generating missions where nobody can hear anybody — a speak range typo, a
// frequency pool that stopped colliding — the superset test above would pass
// vacuously and prove nothing. Each path is asserted separately so a regression
// names which one went quiet.
func TestPropertyWorldsAreAudible(t *testing.T) {
	var direct, radio, speaker, intercom int
	for seed := int64(0); seed < 500; seed++ {
		rng := rand.New(rand.NewSource(seed))
		units, speakers, antennas, scale := randomWorld(rng)
		pr := Propagation{SpeakRangeScale: scale}
		for _, l := range units {
			for _, s := range units {
				if l.session == s.session {
					continue
				}
				rc := Hear(l.self(), s.player(), l.radios, s.txRanges(),
					antennas, speakers, Intercom{}, pr, Spectator{})
				if rc.DirectGain > 0 {
					direct++
				}
				if len(rc.Radios) > 0 {
					radio++
				}
				if len(rc.Speakers) > 0 {
					speaker++
				}
				if rc.Intercom != nil {
					intercom++
				}
			}
		}
	}
	for _, c := range []struct {
		name string
		n    int
	}{
		{"direct", direct}, {"radio", radio},
		{"loudspeaker", speaker}, {"intercom", intercom},
	} {
		if c.n == 0 {
			t.Errorf("no %s paths in 500 random worlds: the superset property "+
				"test is passing vacuously for this path", c.name)
		} else {
			t.Logf("%s paths: %d", c.name, c.n)
		}
	}
}

// ---------------------------------------------------------------------------
// Per-rule tests: from the game to the audience
// ---------------------------------------------------------------------------

// atX is somebody alive and on foot at x metres, with a 20 m voice.
func atX(session uint32, x float64) routeUnit {
	return routeUnit{session: session, pos: Vec3{x, 0, 0}, alive: true, speakDist: 20, hasGame: true}
}

func (u routeUnit) with(radios ...Radio) routeUnit { u.radios = radios; return u }

func (u routeUnit) in(vehicle string, slot int) routeUnit {
	u.vehicle = &Vehicle{ID: vehicle, IntercomSlot: &slot}
	return u
}

func tunedTo(f string) Radio { return Radio{Frequency: f} }
func keyed(f string) Radio   { return Radio{Frequency: f, PTT: true} }

// audience is who hears whom among units, with the default margins.
func audience(speakers []SpeakerRadio, scale float64, units ...routeUnit) map[uint32][]uint32 {
	var peers []routed
	for _, u := range units {
		peers = append(peers, u.routed(speakers, scale, defaultRouteMargin))
	}
	return byTheRule(peers, defaultRouteMargin)
}

func hears(t *testing.T, aud map[uint32][]uint32, speaker, listener uint32) bool {
	t.Helper()
	return slices.Contains(aud[speaker], listener)
}

func TestDirectRoutingCullsByDistance(t *testing.T) {
	aud := audience(nil, 1, atX(1, 0), atX(2, 30), atX(3, 500))
	if !hears(t, aud, 1, 2) {
		t.Error("30 m away is inside a 20 m speak range once the curve tail and margin are added")
	}
	if hears(t, aud, 1, 3) {
		t.Error("500 m away must be culled from direct speech")
	}
}

func TestDirectRoutingHonoursSpeakRangeScale(t *testing.T) {
	if hears(t, audience(nil, 1, atX(1, 0), atX(2, 120)), 1, 2) {
		t.Fatal("120 m is out of range at scale 1")
	}
	// A server that widens every speak range must widen the routing radius with
	// it, or it culls the extra reach it just granted.
	if !hears(t, audience(nil, 4, atX(1, 0), atX(2, 120)), 1, 2) {
		t.Error("scale 4 puts 120 m inside a 20 m base range; routing must follow")
	}
}

func TestRadioRoutingIgnoresDistance(t *testing.T) {
	// 100 km: no radio reaches this unaided.
	aud := audience(nil, 1, atX(1, 0).with(keyed("52.1")), atX(2, 1e5).with(tunedTo("52.1")), atX(3, 1).with(tunedTo("99.9")), atX(4, 1e5).with(tunedTo("99.9")))
	if !hears(t, aud, 1, 2) {
		t.Error("a shared frequency must route at any distance — a tower may relay it")
	}
	if !hears(t, aud, 1, 3) {
		t.Error("1 m away is direct speech regardless of frequency")
	}
	if hears(t, aud, 1, 4) {
		t.Error("a distant listener on another net must be culled")
	}
	if hears(t, aud, 2, 1) {
		t.Error("a radio that is not keyed carries nothing")
	}
}

func TestLoudspeakerRoutingReachesListenersWithNoRadio(t *testing.T) {
	spk := []SpeakerRadio{{Pos: Vec3{1005, 0, 0}, Frequencies: []string{"52.1"}, Range: 20}}
	aud := audience(spk, 1, atX(1, 0).with(keyed("52.1")), atX(2, 1000), atX(3, 2000))
	if !hears(t, aud, 1, 2) {
		t.Error("standing by a loudspeaker on the net is the whole qualification")
	}
	if hears(t, aud, 1, 3) {
		t.Error("out of earshot of the loudspeaker and off the net must be culled")
	}
}

// A loudspeaker's Range is a curve parameter, not a cutoff: volumeAttenuation
// stays above its 0.001 floor out to twice the range, so speakerPaths still
// renders there. Routing has to cover the same radius or it clips the quiet
// edge of every loudspeaker.
func TestLoudspeakerRoutingCoversTwiceTheNominalRange(t *testing.T) {
	const rng = 40.0
	spk := []SpeakerRadio{{Pos: Vec3{1000, 0, 0}, Frequencies: []string{"52.1"}, Range: rng}}
	// Inside 2x, outside 1x.
	if !hears(t, audience(spk, 1, atX(1, 0).with(keyed("52.1")), atX(2, 1000+1.8*rng)), 1, 2) {
		t.Errorf("a listener at %.0f m from a %.0f m loudspeaker is still rendered by "+
			"speakerPaths and must be routed", 1.8*rng, rng)
	}

	// Cross-check against the model rather than trusting the arithmetic here.
	if got := volumeAttenuation(1.8*rng, rng); got <= 0 {
		t.Fatalf("premise broken: volumeAttenuation(%.0f, %.0f) = %v, expected > 0", 1.8*rng, rng, got)
	}
}

func TestIntercomRoutingIgnoresDistance(t *testing.T) {
	aud := audience(nil, 1, atX(1, 0).in("veh1", 0), atX(2, 1e4).in("veh1", 0), atX(3, 1e4).in("veh1", 1), atX(4, 1e4).in("veh2", 0))
	if !hears(t, aud, 1, 2) {
		t.Error("same vehicle, same slot is one intercom at any distance")
	}
	if hears(t, aud, 1, 3) {
		t.Error("a different slot is a different intercom")
	}
	if hears(t, aud, 1, 4) {
		t.Error("a different vehicle is a different intercom")
	}
}

// Slot 0 is a real channel ("Cargo"), so the sentinel has to be -1 and not the
// zero value — the same trap Vehicle.IntercomSlot is a pointer to avoid.
func TestIntercomRoutingTreatsSlotZeroAsReal(t *testing.T) {
	if !hears(t, audience(nil, 1, atX(1, 0).in("veh1", 0), atX(2, 1e4).in("veh1", 0)), 1, 2) {
		t.Error("slot 0 is a real intercom channel")
	}
	// And "not on an intercom" must not match itself.
	if hears(t, audience(nil, 1, atX(3, 0).in("veh1", noIntercomSlot), atX(4, 1e4).in("veh1", noIntercomSlot)), 3, 4) {
		t.Error("two units in a vehicle but off the intercom are not on one together")
	}
	// noVehicle is TFAR's on-foot sentinel and must not act as a shared id.
	if hears(t, audience(nil, 1, atX(5, 0).in(noVehicle, 0), atX(6, 1e4).in(noVehicle, 0)), 5, 6) {
		t.Errorf("%q is the on-foot sentinel, not a vehicle", noVehicle)
	}
}

func TestSpectatorsRouteToEachOtherAtAnyDistance(t *testing.T) {
	dead := func(u routeUnit) routeUnit { u.alive = false; return u }
	aud := audience(nil, 1, dead(atX(1, 0)), dead(atX(2, 1e4)), atX(3, 1e4), atX(4, 0))
	if !hears(t, aud, 1, 2) {
		t.Error("two spectators hear each other at any distance (directReach's first case)")
	}
	// Deliberately over-inclusive: a living listener renders a dead speaker at
	// gain 0, but who is alive races across clients around a death, so routing
	// does not cull on it.
	if !hears(t, aud, 1, 3) || !hears(t, aud, 3, 1) {
		t.Error("a pair involving a dead player is included on purpose; see topicLiving")
	}
	if hears(t, aud, 3, 4) || hears(t, aud, 4, 3) {
		t.Error("two of the living are 10 km apart and hear each other")
	}
}

func TestSessionsWithoutARouteFallBackToBroadcast(t *testing.T) {
	admin := atX(3, 5000)
	admin.hasGame = false // never joined the mission, or their game quit
	aud := audience(nil, 1, atX(1, 0), atX(2, 5000), admin)
	if hears(t, aud, 1, 2) {
		t.Error("a distant player with a route must still be culled")
	}
	if !hears(t, aud, 1, 3) {
		t.Error("a listener the server cannot judge must hear everything")
	}
	if !hears(t, aud, 3, 1) || !hears(t, aud, 3, 2) {
		t.Error("a speaker the server cannot judge must reach everyone")
	}
	if slices.Contains(aud[3], 3) {
		t.Error("a speaker must not be routed its own audio")
	}
}

// ---------------------------------------------------------------------------
// What a route is made of
// ---------------------------------------------------------------------------

func TestARouteTheServerCouldNotGoByIsNone(t *testing.T) {
	var many []Radio
	for i := range maxTopics {
		many = append(many, tunedTo(fmt.Sprint(i)))
	}
	for name, u := range map[string]routeUnit{
		"a position that is not a number": {alive: true, pos: Vec3{math.NaN(), 0, 0}},
		"an infinite position":            {alive: true, pos: Vec3{0, math.Inf(1), 0}},
		"more topics than are allowed":    atX(1, 0).with(many...),
	} {
		if r, ok := RouteFor(u.self(), u.radios, nil, 1); ok {
			t.Errorf("%s: %+v", name, r)
		}
	}
	self := atX(1, 0).self()
	self.Unpositioned = true
	if _, ok := RouteFor(self, nil, nil, 1); ok {
		t.Error("somebody without a position has a route")
	}
}

func TestTopicsAreInOrderOnceAndShortEnough(t *testing.T) {
	long := strings.Repeat("ř", 200)
	u := atX(1, 0).with(tunedTo("52"), keyed("40"), tunedTo("52"), Radio{PTT: true}, tunedTo("bad\xff"), keyed(long)).in(long, 2)
	r, ok := RouteFor(u.self(), u.radios, nil, 0)
	if !ok {
		t.Fatal("no route")
	}
	for _, list := range [][]string{r.Hears, r.Speaks} {
		if !slices.IsSorted(list) || len(slices.Compact(slices.Clone(list))) != len(list) {
			t.Errorf("not in order, or twice: %q", list)
		}
		for _, topic := range list {
			if len(topic) > maxTopic || !utf8.ValidString(topic) {
				t.Errorf("a topic the server refuses: %q", topic)
			}
		}
	}
	if len(r.Hears) != 6 || len(r.Speaks) != 4 {
		t.Errorf("hears %q, speaks %q", r.Hears, r.Speaks)
	}
	// Two crew of one long-named vehicle in different slots stay apart.
	v := atX(2, 1e4).in(long, 3)
	if o, _ := RouteFor(v.self(), nil, nil, 0); slices.ContainsFunc(o.Speaks, func(t string) bool { return slices.Contains(r.Hears, t) }) {
		t.Errorf("a long name lost its slot: %q", o.Speaks)
	}
}
