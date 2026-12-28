package gamevoice

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Voice routing: telling the server enough to decide which listeners could
// *possibly* hear a speaker, so that it does not send every packet to everyone in
// the channel.
//
// RouteFor turns the game into a Route: where the player is, how far their voice
// carries, and the topics they hear and speak on. The server knows nothing of
// radios or vehicles: a voice goes to whoever is inside the speaker's radius or
// hears a topic the speaker speaks on. The rules of a game are here only, so
// another game's plugin can have its own.
//
// This is not a second copy of Hear and must never become one. Hear answers "how
// loud, through which filter, on which ear" from the listener's own game data;
// routing answers the much cruder "is there any chance at all". The server has
// no terrain samples, no obstacle counts, no vehicle isolation and no
// per-listener settings, and it is not going to get them — those measurements
// are made from the *listener's* position by the listener's own game, so they
// never cross the wire between clients.
//
// # The invariant
//
// For every (speaker, listener) pair, whatever Hear renders at a non-zero level
// MUST be let through by the server for the two routes. A false positive
// costs one forwarded packet. A false negative deletes audio, and does it
// intermittently, on the listener's machine, with nothing in the log — the
// worst failure this codebase can produce. Every judgement call below therefore
// resolves toward including the listener.
//
// What makes that tractable is that nearly every propagation effect in this
// package is *subtractive*. Obstacles add metres to the direct distance
// (objectInterceptionMetres), terrain adds metres to the radio distance
// (effectiveRadioDistance), vehicle isolation shortens the speak range and
// lowers the level, hearingVolume and voiceVolume are pure gain, and the
// spectator settings only ever mute. A route that ignores all of them is
// automatically over-inclusive, which is the safe direction.
//
// Three things are *additive* — they let a listener hear someone they otherwise
// could not — and each is a topic in RouteFor:
//
//   - Antenna relay (antennaLoss) extends a radio past its own range. A shared
//     frequency is a topic with no distance test at all.
//   - Radios in speaker mode reach listeners who own no radio whatsoever.
//     Standing near one adds its frequencies to what the player hears.
//   - Intercom and spectator-to-spectator comms ignore distance entirely. One
//     vehicle's intercom slot is a topic, and so is being dead.
//
// Anything added to this package later that *widens* reach has to be reflected
// in RouteFor too, or it will go silently missing at scale.

// Route is what the server is told about one player: see the message
// SetVoiceRoute.
type Route struct {
	Pos Vec3
	// Radius is how far the player's own voice may carry, in metres.
	Radius        float64
	Hears, Speaks []string
}

// The limits of a route: what the server takes.
const (
	maxTopics = 64
	maxTopic  = 80
)

// Who is alive is two topics rather than one, deliberately coarse. Two
// spectators hear each other at any distance (directReach's first case), which
// is the path that genuinely needs one. The other two combinations do not — the
// living never hear the dead at all, and a spectator listening to a living
// player is attenuated by ordinary distance — so the dead hearing the living at
// any distance, and the living the dead, is over-inclusion on purpose.
//
// The reason is a race rather than a rule: each client reports itself from its
// own copy of the sim, and during the second or so around a death the speaker's
// view and the listener's view disagree. Culling on either side of that
// disagreement drops audio at exactly the moment someone is calling out that
// they are hit. Spectators are a small share of a channel and genuinely need
// broadcast among themselves, so the bandwidth this costs is mostly bandwidth
// that would have been spent anyway.
const (
	topicSpectators = "spectators"
	topicLiving     = "living"
)

// speakerEarshotFactor converts a loudspeaker's nominal Range into the radius
// a route has to cover.
//
// It is 2 and not 1, which is the sort of thing that would have shipped as a
// subtle audio-loss bug. speakerPaths gates earshot on
// `volumeAttenuation(d, sp.Range) > 0`, and volumeAttenuation is
// `10^(-1.5·d/Range)` with a hard floor once the gain drops below 0.001 — which
// is not reached until `1.5·d/Range > 3`, i.e. `d > 2·Range`. The Range field is
// a curve parameter, not a cutoff; see the note above volumeAttenuation.
const speakerEarshotFactor = 2.0

// defaultRouteMargin is slack in metres on every distance test, covering the
// age of the position data: positions arrive at ~10 Hz plus one-way network, so
// a peer can be a couple of hundred milliseconds stale. At 10 m/s that is a few
// metres against a 25 m radius. Generous on purpose: the cost of an extra metre
// is a handful of forwarded packets, and the cost of one too few is deleted
// audio.
const defaultRouteMargin = 25.0

// RouteFor is the player's route. scale is the server's
// VoicePolicy.speak_range_scale, which every client applies to every speak
// range (Propagation.SpeakRangeScale); a route that did not would cull on a
// server that has widened its ranges.
//
// ok is false when there is nothing the server could safely go by: no usable
// position, or more topics than it takes. The player then has no route, and
// hears and reaches the whole channel.
func RouteFor(self Self, radios []Radio, speakers []SpeakerRadio, scale float64) (r Route, ok bool) {
	return routeFor(self, radios, speakers, scale, defaultRouteMargin)
}

func routeFor(self Self, radios []Radio, speakers []SpeakerRadio, scale, margin float64) (Route, bool) {
	if self.Unpositioned || !finite(self.Pos) {
		return Route{}, false
	}
	r := Route{Pos: self.Pos, Radius: directRouteRange(self.SpeakDistance, scale)}
	if self.IsAlive {
		r.Speaks = append(r.Speaks, topicLiving)
	} else {
		r.Speaks = append(r.Speaks, topicSpectators)
		r.Hears = append(r.Hears, topicLiving)
	}
	r.Hears = append(r.Hears, topicSpectators)
	for _, rd := range radios {
		if rd.Frequency == "" {
			continue
		}
		// Radio is on frequency match alone, with no distance test. This is the
		// one place routing is much looser than Hear, and it is not laziness.
		// Hear cuts a radio past its transmit range, but antennaLoss can relay
		// a transmission that could never have made the distance on its own,
		// and nets are small, so the test would buy little and risk a lot.
		f := frequencyTopic(rd.Frequency)
		r.Hears = append(r.Hears, f)
		if rd.PTT {
			r.Speaks = append(r.Speaks, f)
		}
	}
	if t := intercomTopic(self.Vehicle); t != "" {
		r.Hears, r.Speaks = append(r.Hears, t), append(r.Speaks, t)
	}
	for _, sp := range speakers {
		// A radio with no range is inert, as in speakerPaths.
		if !(sp.Range > 0) || distance(self.Pos, sp.Pos) > sp.Range*speakerEarshotFactor+margin {
			continue
		}
		for _, f := range sp.Frequencies {
			if f != "" {
				r.Hears = append(r.Hears, frequencyTopic(f))
			}
		}
	}
	// In order, so that a game that lists its radios in another one does not
	// make a new route of it.
	slices.Sort(r.Hears)
	slices.Sort(r.Speaks)
	r.Hears, r.Speaks = slices.Compact(r.Hears), slices.Compact(r.Speaks)
	return r, len(r.Hears) <= maxTopics && len(r.Speaks) <= maxTopics
}

func finite(p Vec3) bool {
	for _, v := range p {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

func frequencyTopic(f string) string { return topic("f " + f) }

// intercomTopic is intercomPath's membership test and nothing else: the enabled
// flag, the sender's tangent and the ducking are all rendering concerns that can
// only ever take the path away. "" is no intercom.
func intercomTopic(v *Vehicle) string {
	if !v.present() || v.slot() == noIntercomSlot {
		return ""
	}
	// The slot first: what is cut off a long name must not be the slot.
	return topic("v " + strconv.Itoa(v.slot()) + " " + v.ID)
}

// topic makes a name the server takes. Both ends of a net cut it alike, so two
// radios on one over-long frequency still meet.
func topic(s string) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) <= maxTopic {
		return s
	}
	n := maxTopic
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// directRouteRange is the radius inside which a speaker's direct speech might
// still be rendered, given their speak range.
//
// directReach applies two independent cutoffs and a listener has to pass both:
// curveGain's tail zeroes at curveCutoff (1.25x) and the audibility gate rejects
// anything past maxDist+audibleMargin. Either bound alone is a valid superset of
// their intersection, so this takes whichever is *larger* — the intersection can
// only shrink, never grow, and which of the two binds depends on SpeakRangeScale
// (they cross at a 60 m range; see the worked table above audibleMargin).
func directRouteRange(speakDist, scale float64) float64 {
	if !(speakDist > 0) || math.IsInf(speakDist, 1) {
		speakDist = DefaultSpeakDistance
	}
	if !(scale > 0) {
		scale = defaultSpeakRangeScale
	}
	maxDist := speakDist * scale
	return max(maxDist*curveCutoff, maxDist+audibleMargin)
}
