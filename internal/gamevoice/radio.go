package gamevoice

import (
	"math"
	"slices"
)

// Radio kinds, as reported by the game integration in Radio.Kind. They select
// the receive filter and the default transmit range.
const (
	KindSW = "sw" // short-wave personal radio
	KindLR = "lr" // long-range backpack radio
	KindDD = "dd" // diver (underwater) radio
)

// Default transmit ranges per radio kind (meters), used when neither the
// transmitting client relays a range nor the local radio reports one. Mirrors
// TFAR's stock radio ranges closely enough for the distance falloff.
//
// The TFAR parser (internal/tfar) reads these through DefaultRange rather than
// keeping a copy.
const (
	defaultRangeSW = 3000.0
	defaultRangeLR = 20000.0
	defaultRangeDD = 300.0
	// AirborneRange is the reach of an aircraft set, TFAR's tf_range on the
	// anarc210 family (40 km): a short-wave radio by kind with a long-range
	// radio's legs.
	AirborneRange = 40000.0
)

// DefaultRange is the transmit range in meters a radio of the given kind falls
// back to when the integration supplies none: 3000 for short-wave, 20000 for
// long-range, 300 for the diver radio. Exported for the TFAR parser, which
// states a range on every radio it reports.
func DefaultRange(kind string) float64 { return defaultRange(kind) }

func defaultRange(kind string) float64 {
	switch kind {
	case KindLR:
		return defaultRangeLR
	case KindDD:
		return defaultRangeDD
	default:
		return defaultRangeSW
	}
}

// RadioPath describes one radio reception of a speaker: the local radio the
// transmission lands on (kind/stereo/volume are the *listener's* radio settings)
// plus the distance-derived error level that drives the receive distortion.
type RadioPath struct {
	// ID is the listener's radio this landed on, copied from Radio.ID. It is
	// opaque — nothing here parses it — and it is what separates two radios of
	// the listener's tuned to the same net, which the frequency cannot. Callers
	// must treat it as advisory: an integration may omit it, and nothing
	// guarantees it is unique (see game-api.md).
	ID         string
	Frequency  string
	Kind       string  // sw | lr | dd — selects the receive filter
	Stereo     string  // left | right | both (default both)
	Volume     float64 // linear gain for this radio (1 = unity)
	ErrorLevel float64 // 0 clear .. ~1 garbled, from distance/range
	// Class and Subtype are the *listener's* radio model, copied from Radio.
	Class   string
	Subtype string
	// TxModel is the **sender's** radio classname for this frequency, from their
	// advertised radio state — not the listener's. It exists for the receive
	// squelch, which TFAR takes from the sender's radio and not from the one it
	// arrives on (plugin.cpp:1005): keying a backpack set into someone's
	// hand-held should give them the backpack's click. The receive *filter*
	// stays Kind, the listener's, as upstream also has it.
	//
	// Empty when the sender did not advertise one; the squelch then falls back
	// to the listener's Kind, which is what it always used before.
	TxModel string
}

// SpeakerRadioPath is a transmission coming out of a radio in speaker mode.
// Unlike RadioPath it is placed in the world at the radio's position rather
// than in-head, and it carries none of the listener's radio settings — the
// listener need not own a radio at all.
type SpeakerRadioPath struct {
	ID        string // the radio object
	Frequency string
	Pos       Vec3
	// Gain is the acoustic falloff from the radio object to the listener.
	Gain       float64
	ErrorLevel float64 // how well the radio itself is receiving
	// LowPassHz is what the hulls between the radio and the listener leave of
	// it, 0 for none.
	LowPassHz float64
}

// Reception is how a remote speaker is heard by the local player: the direct
// (in-world, spatialised) speech gain, plus zero or more radio paths, plus each
// radio playing them out loud nearby, plus the vehicle intercom. A speaker can
// be heard on several paths at once — direct *and* over a radio *and* over the
// intercom — matching TFAR, which mixes them all additively.
type Reception struct {
	DirectGain float64
	// DirectLowPassHz is the corner the direct path should be filtered through,
	// 0 for none. It carries the object-occlusion cutoff *or* the vehicle
	// isolation cutoff — never both, because upstream picks between them in one
	// if/else (see directReach). The filter runs at unity gain in either case;
	// the level each model costs is already in DirectGain.
	DirectLowPassHz float64
	Radios          []RadioPath
	Speakers        []SpeakerRadioPath
	// Intercom is set when the speaker shares a vehicle and an intercom channel
	// with the listener. Nil is the common case.
	Intercom *IntercomPath
}

// Hear computes every audible path from speaker p to the local player.
//
//   - DirectGain is the in-world speech gain (TFAR distance falloff over the
//     speaker's own speak range); the caller spatialises it with Spatialize.
//   - Radios holds one entry per local *radio* that receives p — so a listener
//     with two radios on one of p's frequencies gets two entries, both in range.
//     Volume/stereo/kind
//     come from the *listener's* radio (selfRadios) — that is how loudly and on
//     which ear the local player has that net set. txRanges, keyed by frequency,
//     is the transmitting radio's range relayed from p's client; a missing or
//     zero entry falls back to the local radio's Range, then the per-kind default.
//   - antennas are the mission's radio towers. One in reach of both ends relays a
//     transmission that could not make the distance directly, and can also clean
//     up one that could — see antennaLoss.
//   - speakers are the radios playing out loud. They are matched against what p
//     is transmitting and against nothing the listener owns — see speakerPaths.
//   - Intercom is set when p shares a vehicle and an intercom channel with the
//     local player — see intercom.go. ic carries the listener's intercom
//     settings; the zero value means TFAR's defaults.
//   - pr carries the mission's terrain coefficients; the zero value means TFAR's
//     defaults. Terrain lengthens the radio distance only — direct speech is
//     obstructed by objects instead, in directReach.
//   - sp carries the listener's spectator settings; the zero value means TFAR's
//     defaults, which hear everyone. They can only ever silence a speaker
//     outright — see spectatorMutes.
func Hear(self Self, p Player, selfRadios []Radio, txRanges map[string]float64,
	antennas []Antenna, speakers []SpeakerRadio, ic Intercom, pr Propagation,
	sp Spectator) Reception {
	var rc Reception
	// Before any path is computed: upstream's spectator settings null the whole
	// sample buffer and return (plugin.cpp:507, :518), so there is nothing left
	// to hear a muted speaker on. Both cases that reach here justify the totality
	// — a spectator speaker is already denied radio and intercom below, and a
	// living one is silenced by upstream before its own direct-speech block.
	if spectatorMutes(self, p, sp) {
		return rc
	}
	rc.DirectGain, rc.DirectLowPassHz = directGain(self, p, pr)
	if !p.IsAlive {
		return rc
	}
	// Intercom is speech, not a transmission, so it has to be reachable while the
	// speaker is keying nothing — and it is *only* available then. TFAR puts it at
	// the very top of isOverRadio for the same reason: "Intercom has to be here
	// because it has to be before range==0 check" (clientData.cpp:277).
	if self.IsAlive {
		rc.Intercom = intercomPath(self, p, ic)
	}
	if len(p.TxFrequencies) == 0 {
		return rc
	}
	// A radio playing out loud is a world sound, so it reaches a spectator the
	// same way in-world speech already does (see directReach). Only the in-head
	// radio paths below are denied to the dead.
	rc.Speakers = speakerPaths(self, p, speakers, txRanges, antennas, pr)
	if !self.IsAlive {
		return rc
	}
	// The radio hop is measured on TFAR's *effective* distance, not the raw one:
	// terrain in the way counts as extra metres. Upstream gates both the range
	// cutoff and the error level on it (clientData.cpp:198, plugin.cpp:610), so
	// both below read this value.
	//
	// The antenna search below deliberately does not: AntennaManager::findConnection
	// takes raw Position3Ds, so a tower is reachable on line of sight regardless
	// of what stands between the two players.
	d := effectiveRadioDistance(distance(self.Pos, p.Pos), p.TerrainInterception, pr)
	// Under water a radio hop is charged more per metre (clientData.cpp:203-204):
	// the underwater part of the straight line, scaled by range over
	// distanceForDiverRadio. Only with absolute positions, which is what the
	// 1.0 dialect sends; relative ones say nothing about sea level.
	var underwater float64
	if !self.RelativePositions && !self.Unpositioned {
		underwater = underwaterLength(self.Pos, p.Pos)
	}
	keyed := keyedModels(self, selfRadios)
	for _, rd := range selfRadios {
		if rd.Frequency == "" || !slices.Contains(p.TxFrequencies, rd.Frequency) {
			continue
		}
		// A listener who cannot use a kind of set does not receive on it
		// (clientData.cpp:239, :251): a submerged player is off the net, bar a
		// diver transmission, which their short-wave set takes as a diver set
		// would.
		diverTx := p.TxKinds[rd.Frequency] == KindDD
		switch {
		case rd.Kind == KindLR && !self.canUseLongRange():
			continue
		case rd.Kind == KindDD && !self.canUseDiver():
			continue
		case rd.Kind == KindSW && !self.canUseShortWave() && !(diverTx && self.canUseDiver()):
			continue
		}
		// Half duplex: the set being keyed is not receiving (clientData.cpp:242,
		// :254 exclude the radio whose classname is currentTransmittingRadio).
		if slices.Contains(keyed, radioModel(rd)) {
			continue
		}
		// rng is both this radio's reach and — as TFAR's maxDistanceToAnt — the
		// radius that decides whether the speaker can raise a tower at all. When
		// their client has not relayed a range yet it falls back to *our* radio's,
		// so for the first tick after a key-down a long-range speaker can be
		// measured against a short-wave default and reach no tower. It corrects
		// itself as soon as the relay lands.
		rng := txRanges[rd.Frequency]
		// !(rng > 0) rather than rng <= 0, here and below: NaN fails every
		// comparison, so only this spelling sends it to the fallback. The range
		// comes from another player's client, and a NaN that got past here would
		// reach calcErrorLevel and crash every listener.
		if !(rng > 0) {
			rng = rd.Range
		}
		if !(rng > 0) {
			rng = defaultRange(rd.Kind)
		}
		d := d
		if underwater > 0 && d > 0 {
			d = underwater*(rng/distanceForDiverRadio(pr.WavesLevel)) + (d - underwater)
		}
		var loss float64
		var relayed bool
		if len(antennas) > 0 {
			loss, relayed = antennaLoss(p.Pos, self.Pos, antennas, rng)
		}
		// Spelled so that a NaN distance counts as out of range too.
		if !(d <= rng) && !relayed {
			continue // out of this radio's range, with no tower to carry it
		}
		// TFAR takes min(antenna loss, distance ratio), so a tower improves a
		// marginal signal as well as rescuing an impossible one.
		ratio := d / rng
		if relayed && loss < ratio {
			ratio = loss
		}
		// One path per radio, not per frequency: a listener with a short-wave and
		// a long-range set both tuned to one net hears the transmission through
		// both, each through its own receive filter at its own volume and ear.
		// TFAR does the same — isOverRadio returns a vector and upstream mixes
		// every entry — so the voice really is summed twice. That is the intent,
		// not an oversight to normalise away later.
		// A diver transmission is heard through the diver band whatever set it
		// lands on (LISTEN_TO_DD): the band belongs to the water, not the radio.
		kind := rd.Kind
		if diverTx {
			kind = KindDD
		}
		rc.Radios = append(rc.Radios, RadioPath{
			ID:         rd.ID,
			Frequency:  rd.Frequency,
			Kind:       kind,
			Stereo:     rd.Stereo,
			Volume:     RadioVolume(rd.Volume),
			ErrorLevel: calcErrorLevel(ratio),
			Class:      rd.Class,
			Subtype:    rd.Subtype,
			TxModel:    p.TxModels[rd.Frequency],
		})
	}
	duckIntercom(&rc, ic)
	return rc
}

// SelfReception is how the local player's own transmission comes back to them:
// through their other radios, and through the loudspeakers around them. No
// direct path and no intercom — you are not your own bystander, and neither
// carries a radio transmission.
type SelfReception struct {
	// Radios are our own radios receiving us in-head, one per set. The keyed
	// radio is never among them.
	Radios []RadioPath
	// Speakers are the radios in speaker mode playing us out loud, exactly as
	// the people standing near them hear it.
	Speakers []SpeakerRadioPath
}

// HearSelf computes how the local player hears their own transmission.
//
// Two ways, and a radio is only ever eligible for one of them: TFAR leaves a
// radio switched to speakers out of its frequency report entirely
// (fnc_sendFrequencyInfo.sqf), so a set is either in selfRadios — receiving us
// into an earpiece — or among speakers, playing us out loud. They cannot double
// up.
//
//   - selfRadios: every one of our radios tuned to a frequency we are keying,
//     except the keyed set itself, receives the transmission. Distance zero, so
//     the signal is perfect; the kind, ear and volume are the *receiving*
//     radio's, as they are for any other talker.
//   - speakers: the loudspeaker match, which excludes the keyed radio through
//     the same rule that applies to everyone else (see speakerPaths).
//
// Excluding the keyed set is TFAR's own model — it skips the radio whose
// classname matches currentTransmittingRadio (clientData.cpp:242,254) — applied
// to the one voice upstream never carries: our own.
//
// txFreqs are the frequencies keyed right now, txKinds which of our radios is
// sending on each. The caller feeds the microphone into the returned paths for
// as long as there are any.
//
// Self-monitoring is TFAR-faithful but not to everyone's taste, so it is under a
// user setting. This function has no opinion on it: a caller suppressing it
// passes nil selfRadios and ForeignSpeakers(speakers, self.Nickname), which
// leaves exactly the radios that are not on the listener's person — a world
// sound is nobody's setting to turn off. Filtering the inputs rather than taking
// a flag keeps this package free of user settings, which all live on the bridge.
func HearSelf(self Self, selfRadios []Radio, txFreqs []string,
	txKinds map[string]string, txRanges map[string]float64,
	speakers []SpeakerRadio, antennas []Antenna, pr Propagation) SelfReception {
	var rc SelfReception
	if len(txFreqs) == 0 || !self.IsAlive {
		return rc
	}
	for _, rd := range selfRadios {
		// PTT is what marks the set we are keying — including the entry the Arma
		// bridge synthesizes when that set is itself on speakers and so absent
		// from the frequency report.
		if rd.PTT || rd.Frequency == "" || !slices.Contains(txFreqs, rd.Frequency) {
			continue
		}
		rc.Radios = append(rc.Radios, RadioPath{
			ID:        rd.ID,
			Frequency: rd.Frequency,
			Kind:      rd.Kind,
			Stereo:    rd.Stereo,
			Volume:    RadioVolume(rd.Volume),
			// Zero metres: no range gate, no terrain, no tower, and nothing for
			// the receive distortion to work on.
			ErrorLevel: 0,
			Class:      rd.Class,
			Subtype:    rd.Subtype,
			// No TxModel: these paths carry no squelch at all. The key-up and
			// key-down for our own radios are the *transmit* squelch, which the
			// bridge's diffTxSquelch owns — see applySelfMonitor.
		})
	}
	if len(speakers) > 0 {
		// The talker is us: same position, same name and the same keyed kinds —
		// which is what lets the half-duplex rule recognise our own radios.
		// Terrain interception stays zero, since the listener and the talker are
		// the same person standing in the same place.
		rc.Speakers = speakerPaths(self, Player{
			Nickname:      self.Nickname,
			Pos:           self.Pos,
			TxFrequencies: txFreqs,
			TxKinds:       txKinds,
		}, speakers, txRanges, antennas, pr)
	}
	return rc
}

// maxSpeakerPaths caps how many radios in speaker mode one talker is rendered
// through at once. Each path is a live filter, delay line and ramp, and past a
// handful the extra copies are inaudible under the ones already playing.
const maxSpeakerPaths = 4

// speakerOwnedBy reports whether nickname is carrying this radio.
//
// The empty owner is the load-bearing half: it means the radio is on the ground
// or in a vehicle, not that it belongs to the nameless. A listener whose own
// nickname has not arrived yet owns nothing, which is what keeps a plain
// sp.Owner == nickname from claiming every static radio on the map.
func speakerOwnedBy(sp SpeakerRadio, nickname string) bool {
	return sp.Owner != "" && sp.Owner == nickname
}

// ForeignSpeakers returns the radios in speaker mode that nickname is not
// carrying: the ones on the ground, in vehicles, and on other players.
//
// A radio playing out loud somewhere in the world is a world sound — everyone
// standing near it hears it, and there is nothing personal to suppress. That is
// what makes this the right filter for a listener who has asked not to hear
// themselves come back off their own equipment; see HearSelf.
func ForeignSpeakers(speakers []SpeakerRadio, nickname string) []SpeakerRadio {
	out := speakers
	for i, sp := range speakers {
		if !speakerOwnedBy(sp, nickname) {
			continue
		}
		// First one carried: copy what we have kept so far and switch to
		// appending, so the common case of owning none allocates nothing.
		out = append([]SpeakerRadio(nil), speakers[:i]...)
		for _, sp := range speakers[i+1:] {
			if !speakerOwnedBy(sp, nickname) {
				out = append(out, sp)
			}
		}
		break
	}
	return out
}

// speakerPaths finds the radios in speaker mode that are playing p's
// transmission within earshot of the listener.
//
// This deliberately does not look at the listener's own radios: a radio on
// speaker plays out loud, so whoever is standing near it hears the traffic with
// no radio of their own. That is the whole point of speaker mode.
//
// The two hops are modelled separately. The radio hop is speaker↔talker — can
// the radio object receive the transmission at all, and how cleanly — and the
// acoustic hop is speaker↔listener, a plain distance falloff. TFAR measures the
// radio hop listener↔talker instead, because its plugin does not have the
// speaker's position to hand at that point; the two agree in every reachable
// configuration, since a listener close enough to hear a speaker is close enough
// to stand in for it, and measuring it properly makes the error level mean "how
// well this radio is receiving" rather than something that shifts as the
// listener walks around the room.
// Terrain applies to the radio hop here as well. The sample we hold is the
// listener↔sender path while the hop is sender↔radio, which is the same
// substitution the hop swap above already makes: a listener close enough to hear
// a loudspeaker stands in for it. Upstream reaches the same place from the other
// direction — its speaker range check at clientData.cpp:315 is a plain
// effectiveDistanceTo(sender), terrain and all — so leaving it out would be the
// larger divergence.
func speakerPaths(self Self, p Player, speakers []SpeakerRadio,
	txRanges map[string]float64, antennas []Antenna, pr Propagation) []SpeakerRadioPath {
	// A loudspeaker is a world sound and every gate below is a distance, so a
	// listener with no usable geometry hears none of them. Stated rather than
	// left to the range tests failing on nonsense coordinates: the answer must
	// not depend on how far the garbage happens to land. See Self.Unpositioned.
	if self.Unpositioned {
		return nil
	}
	var out []SpeakerRadioPath
	for _, sp := range speakers {
		if sp.Range <= 0 {
			continue
		}
		owned := speakerOwnedBy(sp, p.Nickname)
		gain, lowPass := loudspeakerReach(self, sp)
		if gain <= 0 {
			continue // out of earshot of the radio itself
		}
		for _, freq := range sp.Frequencies {
			if !slices.Contains(p.TxFrequencies, freq) {
				continue
			}
			// Half duplex, per radio: the one set the talker is keying does not
			// reproduce its own transmission, so neither they nor anyone standing
			// next to them hears it come back out of *that* radio. Their other
			// radios do receive it — a long-range set on their back is genuinely
			// picking up the short-wave they are keying — and one on the ground or
			// in a vehicle has no owner at all, so a static or Zeus radio always
			// plays them out loud.
			//
			// Matched on kind because that is the finest identity the relay
			// carries. It over-reaches only for a player with two radios of the
			// same kind on one net, one of them on speaker. An unknown kind (an
			// older server, or an integration that sends none) matches nothing and
			// so excludes nothing, which is upstream's behaviour.
			if owned && sp.Kind != "" && sp.Kind == p.TxKinds[freq] {
				continue
			}
			// The listener may own no radio at all, so there is no local radio to
			// fall back to for the range. The kind the sender relays picks the
			// default; without one, short-wave, which self-corrects as soon as
			// their own range arrives, as it does for the in-head paths.
			rng := txRanges[freq]
			if !(rng > 0) { // NaN-safe, as in Hear
				rng = defaultRange(p.TxKinds[freq])
			}
			d := effectiveRadioDistance(distance(p.Pos, sp.Pos), p.TerrainInterception, pr)
			loss, relayed := 0.0, false
			if len(antennas) > 0 {
				loss, relayed = antennaLoss(p.Pos, sp.Pos, antennas, rng)
			}
			if !(d <= rng) && !relayed {
				break // this radio cannot receive the transmission
			}
			ratio := d / rng
			if relayed && loss < ratio {
				ratio = loss
			}
			out = append(out, SpeakerRadioPath{
				ID: sp.ID, Frequency: freq, Pos: sp.Pos,
				Gain: gain, ErrorLevel: calcErrorLevel(ratio), LowPassHz: lowPass,
			})
			// One path per radio: a set tuned to several of the talker's
			// frequencies is still one loudspeaker, and emitting a path each
			// would sum identical copies of the same audio.
			break
		}
	}
	if len(out) > maxSpeakerPaths {
		slices.SortFunc(out, func(a, b SpeakerRadioPath) int {
			switch {
			case a.Gain > b.Gain:
				return -1
			case a.Gain < b.Gain:
				return 1
			}
			return 0
		})
		out = out[:maxSpeakerPaths]
	}
	return out
}

// loudspeakerReach is how loud a radio playing out loud is to the listener, and
// the low-pass a hull between them puts on it. As TFAR's processGroundSpeaker
// (plugin.cpp:645-659): the isolation of both vehicles shortens the reach, lowers
// the level and dulls the sound, and inside the same vehicle there is none.
//
// Upstream also drops it for a talker who is in the listener's vehicle, wherever
// the radio stands. That is a slip of theirs and not repeated.
func loudspeakerReach(self Self, sp SpeakerRadio) (gain, lowPassHz float64) {
	d := distance(self.Pos, sp.Pos)
	loss := vehicleIsolationLoss(self.Vehicle, sp.Vehicle)
	if loss < isolationBypass || sameVehicle(self.Vehicle, sp.Vehicle) {
		return volumeAttenuation(d, sp.Range), 0
	}
	return volumeAttenuation(d, sp.Range*(1-loss)) * math.Pow(1-loss, isolationGainExponent), isolationCutoffHz(loss)
}

// antennaLoss finds the tower best able to relay a transmission from a speaker
// at `from` to the local listener at `to`, mirroring TFAR's
// AntennaManager::findConnection.
//
// senderRange is TFAR's maxDistanceToAnt — the *speaker's* radio range, which is
// what decides whether they can raise the tower at all. A tower qualifies when
// it is within senderRange of the speaker and within its own Range of us; of
// those, the one with the lowest combined loss carries the transmission.
//
// Both predicates are strict, so each loss term is in [0,1) and the result is in
// [0,2) — which is what keeps calcErrorLevel's output inside [0,1], an invariant
// the radio effect depends on. Reports false when no tower can bridge the two.
//
// Cost is one pass per call. That is fine here because Hear only reaches it for
// a speaker already keying a frequency we monitor — typically none. If it ever
// needs to be cheaper, note that the lossTo term depends only on the listener,
// so it can be precomputed once per update rather than per radio.
func antennaLoss(from, to Vec3, antennas []Antenna, senderRange float64) (float64, bool) {
	if senderRange <= 0 {
		return 0, false
	}
	best, found := 0.0, false
	for _, a := range antennas {
		if a.Range <= 0 {
			continue
		}
		dFrom, dTo := distance(a.Pos, from), distance(a.Pos, to)
		if dFrom >= senderRange || dTo >= a.Range {
			continue // the speaker cannot raise it, or it cannot reach us
		}
		if loss := dTo/a.Range + dFrom/senderRange; !found || loss < best {
			best, found = loss, true
		}
	}
	return best, found
}

// RadioVolume normalises a radio's reported volume to a linear gain. The
// game-API contract is that Radio.Volume is already a linear multiplier; a
// non-positive value (the common "unset" case) falls back to unity so a radio
// is never silently muted by a missing field.
func RadioVolume(v float64) float64 {
	if v <= 0 {
		return 1
	}
	return v
}

// errorLevels is TFAR's calcErrorLevel lookup (ts/src/RadioEffect.hpp): the raw
// distance/range ratio (0..1) is mapped through this curve so the receive
// distortion ramps up sharply near the edge of range.
var errorLevels = [13]float64{
	0.0, 0.150000006, 0.300000012, 0.600000024, 0.899999976,
	0.950000048, 0.960000038, 0.970000029, 0.980000019,
	0.995000005, 0.997799993, 0.998799993, 0.99999,
}

// calcErrorLevel maps a raw distance/range ratio to the effect's error level by
// linear interpolation through errorLevels, mirroring TFAR's SimpleRadioEffect.
//
// Like TFAR, this clamps the table *index* and not the ratio, so the last
// segment keeps interpolating past a ratio of 1 and would cross 1.0 at about
// 2.108. Every ratio we produce is below that — antenna loss is strictly under 2
// — but the result is clamped anyway: the radio effect reads the error level as
// a proportion, so a value above 1 would drive its foldback threshold negative
// and invert its ring-mod blend rather than merely sounding bad.
//
// The ratio is bounded on both sides before it becomes an index, because
// int(NaN) and int(±Inf) come out as the minimum int64 and the lookup would
// panic. !(ratio >= 0) catches NaN as well as negatives — the builtin min and
// max would not, since they propagate NaN — and anything past 10 already maps
// to the clamped 1.
func calcErrorLevel(ratio float64) float64 {
	if !(ratio >= 0) {
		ratio = 0
	}
	ratio = min(ratio, 10)
	part := min(int(ratio*10), len(errorLevels)-2)
	from := errorLevels[part]
	to := errorLevels[part+1]
	return min(1, from+(to-from)*(ratio-float64(part)/10))
}

// radioModel is what half duplex compares: the classname when the
// integration sends one, which is what upstream compares, else the id.
func radioModel(r Radio) string {
	if r.Class != "" {
		return r.Class
	}
	return r.ID
}

// keyedModels is the models of the sets the listener is keying, when they
// are half duplex; nil when every set receives (Self.FullDuplex nil or true).
func keyedModels(self Self, radios []Radio) []string {
	if self.FullDuplex == nil || *self.FullDuplex {
		return nil
	}
	var out []string
	for _, r := range radios {
		if r.PTT {
			out = append(out, radioModel(r))
		}
	}
	return out
}
