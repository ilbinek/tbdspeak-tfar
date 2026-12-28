package tfar

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// This file turns the session's TFAR state into the gamevoice.State the client
// renders. The rule for what gets resolved here rather than in gamevoice: TFAR's
// own curves and conventions — the speaker volume → distance curve, the
// occlusion cutoff, the lowered-headset factor, the tangent → radio attribution
// — resolve here, where the TFAR names are; physics resolves in gamevoice.

func boolPtr(v bool) *bool { return &v }

func intPtr(v int) *int { return &v }

// voiceVolumeOf is the state form of a unit's tf_voiceVolume: absent at unity,
// which is what nearly every unit reports for the whole mission, and explicit
// otherwise — including 0. Follows HearingVolume; see the field comment on unit
// for why the absent case cannot simply be the zero value.
func voiceVolumeOf(v float64) *float64 {
	if v == defaultVoiceVolume {
		return nil
	}
	return &v
}

// vehicleOf converts a parsed descriptor to its gamevoice form, or nil for a
// unit that is not in a vehicle. The slot is always stated explicitly,
// including -1, so nothing downstream has to guess.
func vehicleOf(v vehicleDesc) *gamevoice.Vehicle {
	if !v.present() {
		return nil
	}
	return &gamevoice.Vehicle{
		ID: v.id, Isolation: v.isolation, TurnedOut: v.turnedOut,
		IntercomSlot: intPtr(v.slot),
	}
}

// buildState snapshots the aggregated TFAR data into the client's game state,
// as of now.
func (s *Session) buildState(now time.Time) gamevoice.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireUnitsLocked(now)
	gs := gamevoice.State{Self: gamevoice.Self{
		Nickname: s.selfNick, IsAlive: s.alive, CanSpeak: boolPtr(true),
		SpeakDistance: s.speakDist, Unpositioned: s.selfUnpositionedLocked(),
		RelativePositions: s.dialect == dialectLegacy,
		// full_duplex defaults to off in TFAR (settings.hpp), so an unset key
		// is half duplex; stated explicitly so the model never falls back to
		// its own nil, which means the opposite.
		FullDuplex: boolPtr(isTrue(s.config["full_duplex"])),
	}, AutoMove: boolPtr(s.autoMoveLocked())}
	if s.hearingVolume != defaultHearingVolume {
		hv := s.hearingVolume
		gs.Self.HearingVolume = &hv
	}
	ic := s.intercomSettingsLocked()
	gs.Intercom = &gamevoice.Intercom{
		Enabled: boolPtr(ic.enabled), Volume: ic.volume, Ducking: ic.ducking,
	}
	gs.Propagation = &gamevoice.Propagation{
		TerrainCoefficient:    s.terrainCoef,
		ReceivingDistanceMult: s.recvDistMult,
		WavesLevel:            s.waves,
	}
	sp := s.spectatorSettingsLocked()
	gs.Spectator = &gamevoice.Spectator{
		MuteOthers:     sp.muteOthers,
		HearFriendlies: boolPtr(sp.hearFriendlies),
		HearEnemies:    boolPtr(sp.hearEnemies),
	}
	objStrength := s.objectStrengthLocked()
	if u := s.units[s.selfNick]; u != nil {
		gs.Self.Pos = u.pos
		gs.Self.Dir = dirVec(u.dir)
		// FREQ carries our own alive flag, but on 1.0 only lands every ~2 s. Our
		// POS entry moves faster in both directions: KILLED latches death
		// instantly, and canSpeak proves we are alive again after a respawn
		// before FREQ catches up. That second half is a 1.0 property and does
		// not hold on 0.9.12 — see selfAliveLocked, which owns the difference.
		gs.Self.IsAlive = s.selfAliveLocked(u)
		gs.Self.IsSpectator = u.spectator
		gs.Self.CanSpeak = boolPtr(u.canSpeak)
		if u.useKnown {
			gs.Self.CanUseShortWave = boolPtr(u.useSW)
			gs.Self.CanUseLongRange = boolPtr(u.useLR)
			gs.Self.CanUseDiver = boolPtr(u.useDD)
		}
		gs.Self.VoiceVolume = voiceVolumeOf(u.voiceVolume)
		gs.Self.Vehicle = vehicleOf(u.vehicle)
	}
	cone := s.voiceConeLocked()
	for name, u := range s.units {
		if name == s.selfNick {
			continue
		}
		var facing vec3 // none is as loud on every side
		if cone {
			facing = u.facing()
		}
		gs.Players = append(gs.Players, gamevoice.Player{
			Nickname: name, Pos: u.pos, Dir: facing,
			IsAlive: u.alive(), IsSpectator: u.spectator, IsEnemy: u.enemy,
			CanSpeak: boolPtr(u.canSpeak), VoiceVolume: voiceVolumeOf(u.voiceVolume),
			Vehicle:             vehicleOf(u.vehicle),
			TerrainInterception: float64(u.terrainInt),
			ObjectInterception:  u.objectInt,
			OcclusionCutoffHz:   occlusionCutoff(u.objectInt, objStrength),
		})
	}
	// Players in a stable order: the map's would reshuffle 13 times a second,
	// and the client sweeps and logs against this list.
	sort.Slice(gs.Players, func(i, j int) bool { return gs.Players[i].Nickname < gs.Players[j].Nickname })
	// Every enumerated radio, silenced ones included: matchKeyedRadio returns an
	// index into s.radios and buildState marks gs.Radios at that index, so the
	// two lists have to stay parallel until the tangents have been attributed.
	// The silenced ones are filtered out again at the end.
	//
	// A lowered headset takes every radio in it down ×0.1 (plugin.cpp:626-629),
	// as it does the intercom (intercomSettingsLocked). Only these: a radio in
	// speaker mode plays into the room, not the headset, and upstream exempts
	// it the same way.
	headset := 1.0
	if isTrue(s.config["headsetLowered"]) {
		headset = headsetLoweredGain
	}
	for _, r := range s.radios {
		subtype := s.radioSubtypes[r.class]
		gs.Radios = append(gs.Radios, gamevoice.Radio{
			ID: r.id, Kind: r.kind, Frequency: r.freq, Volume: r.volume * headset,
			Stereo: r.stereo, Range: radioRange(r.kind, subtype),
			Class: r.class, Subtype: subtype,
		})
	}
	// Sorted by netID rather than emitted in map order: the listener breaks a
	// tie between two equally lossy towers by taking the first, so a list that
	// reshuffled 13 times a second would make that choice arbitrary.
	if len(s.towers) > 0 {
		ids := make([]string, 0, len(s.towers))
		for id := range s.towers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		gs.Antennas = make([]gamevoice.Antenna, 0, len(ids))
		for _, id := range ids {
			t := s.towers[id]
			gs.Antennas = append(gs.Antennas, gamevoice.Antenna{ID: id, Pos: t.pos, Range: t.rng})
		}
	}
	// Speakers, resolved from TFAR's volume curve to a plain audible radius and
	// sorted for the same reason as the towers. Dropped wholesale once the set
	// has gone unrestated for too long: TFAR replaces it on every SPEAKERS
	// command, so silence past that means there is nothing left to play.
	if len(s.speakers) > 0 && now.Sub(s.speakersSeen) <= speakerExpiry {
		ids := make([]string, 0, len(s.speakers))
		for id := range s.speakers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			sp := s.speakers[id]
			rng := speakerAudibleRange(sp.volume, s.speakerDist)
			if rng <= 0 {
				continue
			}
			pos := sp.pos
			if !sp.hasPos {
				// A carried radio is wherever its owner is: the addon sends an
				// empty position and leaves the lookup to us. Drop the record when
				// the owner has gone stale rather than putting a loudspeaker at the
				// map origin, which is what made carried speakers inaudible.
				u := s.units[sp.owner]
				if u == nil {
					continue
				}
				pos = u.pos
			}
			gs.SpeakerRadios = append(gs.SpeakerRadios, gamevoice.SpeakerRadio{
				ID: id, Owner: sp.owner, Kind: sp.kind, Pos: pos,
				Frequencies: sp.freqs, Range: rng, Vehicle: vehicleOf(sp.vehicle),
			})
		}
	}
	s.dropReleasedLocked(now)
	s.pruneAttributionLocked()
	// Mark the keyed radios for transmit, adding one if a tangent names no radio
	// we enumerated. The transmit range (and kind) come from the TANGENT message,
	// so prefer those over the per-kind default.
	//
	// One tangent may be held per kind, and each marks exactly one radio. Marking
	// every radio on the keyed frequency — which is what this did while the
	// frequency was the only identity a radio had — meant that a player with a
	// short-wave and a long-range set both tuned to one net transmitted on both
	// whichever key they pressed, with the pressed radio's range applied to both.
	//
	// The dead never transmit. TFAR is supposed to release our tangents on death,
	// but its KILLED/RELEASE_ALL_TANGENTS handlers can miss (and a player who died
	// still holding the key never sends a RELEASED), so gate on our own life state
	// here: this client is authoritative about whether it is transmitting, and
	// everyone else learns it from the relay we publish.
	// What the local player can key: TFAR lets a short-wave set transmit on
	// (canUseSWRadio || canUseDDRadio) and a long-range one on canUseLRRadio
	// (clientData.cpp:170-172), and re-routes a submerged sender's short-wave
	// transmission to the diver band when they cannot use the set
	// (clientData.cpp:164-171). Under water means below sea level, which
	// only the 1.0 dialect's absolute positions can say; 0.9.12 has its own
	// diver list and TANGENT_DD instead.
	self := s.units[s.selfNick]
	canKey := func(kind string) bool {
		if self == nil || !self.useKnown {
			return true
		}
		switch kind {
		case "lr":
			return self.useLR
		default:
			return self.useSW || self.useDD
		}
	}
	submerged := self != nil && self.useKnown && !self.useSW && self.pos[2] < 0 && s.dialect != dialectLegacy
	if len(s.tangents) > 0 && gs.Self.IsAlive {
		// A fixed kind order rather than the map's: an unmatched tangent appends,
		// and a list that reordered itself 13 times a second would make every
		// index downstream arbitrary — the same reason the towers above are
		// sorted.
		for _, kind := range []string{"sw", "lr", "dd"} {
			t, ok := s.tangents[kind]
			if !ok || t.freq == "" || !canKey(kind) {
				continue
			}
			if i := matchKeyedRadio(s.radios, t); i >= 0 {
				gs.Radios[i].PTT = true
				if kind == "sw" && submerged {
					gs.Radios[i].Kind = "dd"
				}
				if t.rng > 0 {
					gs.Radios[i].Range = t.rng
				}
				if s.radios[i].off {
					// A silenced radio survives the filter below because it is
					// keyed, and the client reads a non-positive volume as
					// "unset" and restores it to unity anyway — so state the
					// unity rather than leaving a 0 to be reinterpreted. This is
					// the level the synthesized radio below has always used for
					// the same case; what is new is that it is the real radio,
					// with its own id, kind and ear.
					gs.Radios[i].Volume = 1
				}
				s.logAttributionLocked(t, &gs.Radios[i])
				continue
			}
			s.logAttributionLocked(t, nil)
			rng := t.rng
			if rng <= 0 {
				rng = gamevoice.DefaultRange(t.kind)
			}
			// The id namespaces are disjoint by construction: radioID always
			// contains a '#', so a synthesized transmit-only radio can never
			// collide with an enumerated one.
			id := "tx:" + t.kind + ":" + t.freq
			if t.class != "" {
				id = "tx:" + t.kind + ":" + t.class
			}
			txKind := t.kind
			if txKind == "sw" && submerged {
				txKind = "dd"
			}
			gs.Radios = append(gs.Radios, gamevoice.Radio{
				ID: id, Kind: txKind, Frequency: t.freq, Volume: 1,
				Stereo: "both", Range: rng, PTT: true,
				Class: t.class, Subtype: t.subtype,
			}) // volume/stereo are the listener's settings; ours are not enumerated
		}
	}
	gs.Radios = dropSilentRadios(gs.Radios, s.radios)
	return gs
}

// logAttributionLocked records which radio a held tangent was attributed to, or
// that none was found. r is the marked state entry, nil when nothing matched
// and buildState is about to synthesize one.
//
// This is the one question a "the wrong radio keyed" report turns on, and it has
// never been answerable after the fact: the client's debug tab shows the current
// answer live, but a mission is over by the time anyone files the report. One
// line per press in the log settles it without a repro.
//
// Logged on change rather than per tick — buildState runs at 13.3 Hz and a
// tangent is held for seconds — and deliberately without a dump cap, unlike the
// raw-command dumps: a line costs one key press, so a player cannot fill the disk
// without also filling the net. s.mu held.
func (s *Session) logAttributionLocked(t tangent, r *gamevoice.Radio) {
	line := fmt.Sprintf("tangent %s freq=%q class=%q subtype=%q -> ",
		t.kind, t.freq, t.class, t.subtype)
	if r == nil {
		line += "no enumerated radio, synthesizing a transmit-only one"
	} else {
		line += fmt.Sprintf("id=%q kind=%s stereo=%s range=%v subtype=%q",
			r.ID, r.Kind, r.Stereo, r.Range, r.Subtype)
	}
	if s.lastAttribution[t.kind] == line {
		return
	}
	if s.lastAttribution == nil {
		s.lastAttribution = map[string]string{}
	}
	s.lastAttribution[t.kind] = line
	s.logf("%s", line)
}

// pruneAttributionLocked forgets the kinds no longer being keyed, so the next
// press of the same key logs its attribution again instead of being suppressed as
// unchanged. s.mu held.
func (s *Session) pruneAttributionLocked() {
	for kind := range s.lastAttribution {
		if _, held := s.tangents[kind]; !held {
			delete(s.lastAttribution, kind)
		}
	}
}

// dropSilentRadios removes the radios the player has turned fully down, now that
// the tangents have been attributed and the indices have done their work. A
// silenced radio that is being keyed stays: it transmits, and it has to reach the
// client as itself so the local squelch clicks in its kind and its ear.
//
// radios is the state's list, info the parallel s.radios it was built from —
// parallel only up to len(info), since a tangent that matched nothing appends
// synthesized entries past the end. Those are never silent.
func dropSilentRadios(radios []gamevoice.Radio, info []radioInfo) []gamevoice.Radio {
	out := radios[:0]
	for i, r := range radios {
		if i < len(info) && info[i].off && !r.PTT {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// kindsCompatible reports whether a tangent of one kind may be attributed to a
// radio of another.
//
// Equal kinds always. Short-wave and diver interchangeably, because TANGENT_DD
// is not dispatched by the addon: a diver keying up arrives claiming to be
// short-wave, so refusing the pair would leave them unable to key the radio they
// are holding.
//
// Long-range is compatible with nothing but long-range, and that is the point of
// this function. TANGENT_LR is only ever a long-range radio and TANGENT is never
// one, so a match across that line is wrong in every case — and it is what let a
// short-wave key mark the long-range set as transmitting, which then clicked in
// the long-range timbre, in the long-range radio's ear, at the short-wave's
// range. Anything that reaches for a radio without checking this is the bug
// B16 was supposed to have closed.
func kindsCompatible(tangent, radio string) bool {
	if tangent == radio {
		return true
	}
	return (tangent == "sw" || tangent == "dd") && (radio == "sw" || radio == "dd")
}

// matchKeyedRadio finds which of the enumerated radios a held tangent belongs
// to, returning its index or -1 when none fits. The index is valid in gs.Radios
// too: buildState appends them from s.radios in order, before anything else can
// grow the slice.
//
// Every rung is gated on kindsCompatible, so none of them can cross the
// short-wave/long-range line however little else it has to go on. Within that,
// they degrade from the most specific evidence to the least, first hit wins:
//
//  1. Classname and frequency. Two radios of one kind on one net are otherwise
//     indistinguishable, and this is the only thing that separates them.
//  2. Frequency. The baseline: TANGENT_LR is only ever a long-range radio, so a
//     short-wave set on the same net is not swept up with it.
//  3. Classname, frequency mismatched. Below the frequency rungs deliberately —
//     TFAR emits a radio's additional channel as a second FREQ entry carrying
//     the same classname, so a class hit on the wrong channel must never beat a
//     frequency hit on the right one.
//  4. Frequency alone, kind ignored *within* a compatible pair. This is the
//     short-wave/diver rung from A8 and nothing else; against a long-range radio
//     it finds nothing, which is the right answer — buildState then synthesizes
//     a transmit-only radio of the keyed kind rather than hijacking a radio the
//     player did not key.
//
// Ties within a rung go to the lowest index. Two identical radios on one
// frequency are genuinely indistinguishable without a classname, and exactly one
// of them is keyed: picking one is right half the time, and marking both is
// wrong every time.
func matchKeyedRadio(radios []radioInfo, t tangent) int {
	if t.class != "" {
		for i, r := range radios {
			if r.class == t.class && r.freq == t.freq && kindsCompatible(t.kind, r.kind) {
				return i // same radio model, same net: as certain as we get
			}
		}
	}
	for i, r := range radios {
		if r.freq == t.freq && r.kind == t.kind {
			return i
		}
	}
	if t.class != "" {
		for i, r := range radios {
			if r.class == t.class && kindsCompatible(t.kind, r.kind) {
				return i
			}
		}
	}
	for i, r := range radios {
		if r.freq == t.freq && kindsCompatible(t.kind, r.kind) {
			return i
		}
	}
	return -1
}

// facing is the unit's direction for the voice cone: dirVec of its heading, or
// the zero vector — "no facing", which the cone treats as unity — when the
// addon never reported one.
func (u *unit) facing() vec3 {
	if !u.hasDir {
		return vec3{}
	}
	return dirVec(u.dir)
}

// dirVec encodes an Arma heading (degrees clockwise from north) as a unit
// direction vector [x, y, z]. The client recovers the bearing with
// atan2(x, y), so this round-trips back to the same heading for display.
func dirVec(deg float64) vec3 {
	r := deg * math.Pi / 180
	return vec3{math.Sin(r), math.Cos(r), 0}
}

// radioRange is the reach a radio reports: the kind's default, except that
// an airborne set reaches TFAR's 40 km. The subtype is only known once the
// set has been keyed, so until then an aircraft radio has a short-wave
// radio's reach, as it had before the airborne band existed.
func radioRange(kind, subtype string) float64 {
	if strings.EqualFold(subtype, "airborne") {
		return gamevoice.AirborneRange
	}
	return gamevoice.DefaultRange(kind)
}
