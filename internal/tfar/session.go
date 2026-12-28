// Package tfar understands Task Force Arma 3 Radio's extension protocol: the
// tab-delimited verbs the stock TFAR addon hands to "task_force_radio_pipe"
// callExtension, in both of its dialects (the 1.0 line and 0.9.12).
//
// A Session is fed those verbs verbatim — by the extension link, which
// forwards every callExtension string the Arma extension receives, or by
// anything else that has captured them — and turns them into the
// gamevoice.State the client's audio model consumes, plus the synchronous
// reply Arma expects for each call. It also runs the mission's session state
// machine (join the radio channel when a mission starts feeding data, leave when
// it ends). The extension DLL itself knows none of this: it is a dumb bridge,
// so TFAR support evolves here without a rebuild of the DLL.
//
// The package keeps no clock of its own. Every entry point takes the time the
// caller observed the input at, so tests can run a mission in microseconds and
// the client can pass the moment a frame arrived.
package tfar

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// vec3 is gamevoice.Vec3 under the name the parser has always used.
type vec3 = gamevoice.Vec3

// directSpeechFreq is the pseudo-frequency TFAR keys when the speak-volume
// modifier forces direct speech; it must never be treated as a radio.
const directSpeechFreq = "directSpeechFreq"

// unitExpiry is how long a unit survives without a POS update before we forget
// it. TFAR refreshes far players every TFAR_FAR_PLAYER_UPDATE_TIME (3.5 s), so
// this is comfortably above the slowest legitimate cadence. Without it, a unit
// TFAR stops reporting keeps its last known position and life state forever.
const unitExpiry = 10 * time.Second

// radioInfo is one of the local player's monitored radios, parsed from a TFAR
// FREQ token like "150.000A|1|both|radio_0": frequency (with its code), the
// radio kind (sw/lr, from which FREQ list it came), and the stereo ear setting.
type radioInfo struct {
	freq   string
	kind   string
	stereo string  // both | left | right, decoded from TFAR's numeric setting
	volume float64 // linear gain, decoded from TFAR's 0..10 volume
	// class is the token's 4th field verbatim — TFAR's radio classname
	// ("tf_anprc152"), empty when the token is short. Not interpreted here: it
	// tells two radios apart, matches a tangent to the radio that fired it, and
	// reaches the client as radioData.Class, where it selects the squelch.
	class string
	// id is this radio's identity on the game API, synthesized by parseRadios.
	// See radioID for the format and why it is stable.
	id string
	// off marks a radio turned fully down. It is kept in the list rather than
	// discarded so a tangent can still be attributed to it: dropping it at parse
	// time left matchKeyedRadio with nothing of the keyed radio's kind to find,
	// and its last rung then reached for whatever else sat on the frequency.
	// buildState omits an off radio from the payload unless it is the one being
	// keyed — a silenced radio must not come back as a receive path.
	off bool
}

// tangent is one held push-to-talk, as reported by a TANGENT verb.
//
// TFAR binds one tangent per radio kind, so the four scalars this replaced could
// only ever describe a single keyed radio: pressing the long-range key while the
// short-wave one was held overwrote the short-wave transmission outright, and
// releasing either one cleared both. Holding two radios open at once is ordinary
// play — a section leader monitoring their squad on short-wave and command on
// long-range keys both — so each kind now gets its own slot.
type tangent struct {
	freq string
	rng  float64 // transmit range in meters, from the TANGENT message
	kind string  // sw | lr | dd, from the verb name
	// class is the radio classname from the TANGENT tail, empty when the message
	// does not carry one. Used only to pick between radios that a frequency and
	// kind cannot separate — see matchKeyedRadio.
	class string
	// subtype is the TANGENT tail's effect family (digital / digital_lr /
	// airborne / phone). Not used for matching — it is recorded onto the radio
	// this tangent is attributed to, so the client can theme its squelch.
	subtype string
	// until is when a released key stops transmitting: TFAR_tangentReleaseDelay
	// keeps the radio open for a moment, so the last word is not cut off. Zero
	// while the key is down.
	until time.Time
}

// tower is one mission-placed radio tower, from TFAR's antennas addon. It
// relays a transmission that cannot reach the listener directly. The range is
// supplied per tower by the mission (TFAR_antennas_fnc_initRadioTower; the
// stock TFAR_Land_Communication_F registers itself at 50 km) — there is no
// default, and a tower with no usable range is inert.
type tower struct {
	pos vec3
	rng float64
}

// speakerRadio is one radio switched to speaker mode, from TFAR's SPEAKERS
// command. It plays its traffic out loud from where the radio object stands, so
// anyone near enough hears it — with no radio of their own.
//
// A radio carried by a player has no position of its own on the wire: the addon
// sends the owner's name and an empty position, leaving the plugin to take the
// position from the unit it already tracks. hasPos says which of the two kinds
// of record this is; buildState resolves the rest.
type speakerRadio struct {
	id     string
	owner  string
	kind   string // sw | lr, from the record id — see speakerKindOf
	pos    vec3
	hasPos bool
	freqs  []string
	volume float64
	// vehicle is what the radio stands in: its hull is between the radio and
	// everybody outside.
	vehicle vehicleDesc
}

// speakerKindOf reads the radio kind out of a SPEAKERS record id. The addon
// never states it, but every producer picks the id from the same two shapes:
// a short-wave set is identified by its item classname (TFAR_fnc_radiosList
// returns classnames), and anything long-range — a backpack carried or on the
// ground, a vehicle set — by a netID, optionally with the settings name
// appended for a vehicle seat. A TFAR classname never starts `<digits>:`.
//
// The kind is what makes the half-duplex rule per *radio* rather than per
// player: keying a short-wave must not silence the long-range set on your back
// that is genuinely receiving you.
func speakerKindOf(id string) string {
	if hasNetIDPrefix(id) {
		return "lr"
	}
	return "sw"
}

// hasNetIDPrefix reports whether id opens with Arma's `<digits>:<digits>`
// network id.
func hasNetIDPrefix(id string) bool {
	colon := strings.IndexByte(id, ':')
	if colon <= 0 || colon+1 >= len(id) {
		return false
	}
	for i := 0; i < len(id); i++ {
		if i == colon {
			continue
		}
		if id[i] < '0' || id[i] > '9' {
			// Digits up to the colon and at least one after it is enough: a
			// vehicle seat appends its settings name (`2:31driver_radio_settings`).
			return i > colon+1
		}
	}
	return true
}

// SPEAKERS packs its records with two separators, and they are the reverse of
// the tower verbs' — records are split on the vertical tab and the fields
// inside a record on the newline. Getting them the wrong way round parses the
// whole payload as one malformed record and silently yields no speakers.
const (
	speakerRecordSep = "\x0b"
	speakerFieldSep  = "\n"
)

// vehicleFieldSep separates the fields of TFAR's vehicle descriptor. The addon
// joins them with `toString [16]`, i.e. DLE (fnc_vehicleId.sqf:53) — a control
// character precisely so a vehicle name or a printed velocity array can never
// contain it.
const vehicleFieldSep = "\x10"

// noVehicle is the magic value fnc_vehicleId.sqf returns for a unit that is
// neither in a vehicle nor signed on to the external intercom, and for any
// spectator (fnc_preparePositionCoordinates.sqf:31). TFAR stores the literal
// string and compares against it rather than using an empty name.
const noVehicle = "no"

// noIntercomSlot is TFAR's "this unit is not on an intercom" sentinel. Slot 0 is
// a real channel ("Cargo"), so the distinction matters.
const noIntercomSlot = -1

// turnedOutIsolation is the literal TFAR sends in the isolation field for a unit
// whose head is out of the hatch. It means isolation 0, but is kept as a string
// upstream so the plugin could one day tell it apart from a genuinely
// unisolated vehicle (fnc_vehicleId.sqf:49).
const turnedOutIsolation = "turnout"

// defaultSpeakerDistance is TFAR's TF_speakerDistance, used until a FREQ
// message tells us what the mission has it set to.
const defaultSpeakerDistance = 20.0

// underwaterRadioDepth is TFAR's TF_UNDERWATER_RADIO_DEPTH (XEH_preInit.sqf),
// the depth at which a long-range radio still works. Speaker records for a
// carried radio carry the owner's height in their last field, and this is the
// floor the addon itself applies to the vehicle case.
const underwaterRadioDepth = -3.0

// speakerKeySep composes a speaker's map key from its owner and its record id.
// A carried short-wave radio is identified by its item classname
// (TFAR_fnc_radiosList returns classnames), so two players carrying the same
// model on speaker would otherwise collide on one key and one would silently
// replace the other. Unit separator: TFAR never puts a control character in
// either half.
const speakerKeySep = "\x1f"

// TFAR's intercom settings, until SETCFG tells us otherwise. From the plugin's
// own defaults (ts/src/settings.hpp:11-31) — note fnc_sendPluginConfig.sqf
// carries a stale 0.3 fallback for the volume, but CBA always defines
// TFAR_intercomVolume at 0.1, so 0.1 is what a mission actually starts with.
const (
	defaultIntercomVolume  = 0.1
	defaultIntercomDucking = 0.2
)

// headsetLoweredGain is what TFAR multiplies the intercom and every radio in
// the headset by while the headset is lowered (plugin.cpp:626-629, 713-715).
const headsetLoweredGain = 0.1

// Propagation defaults, from TFAR's own (server_radio_data.hpp:74,
// task_force_radio.hpp:79, settings.hpp:26). Used until a FREQ tail or a SETCFG
// tells us what the mission has them set to.
const (
	// defaultTerrainCoef is TFAR_fnc_calcTerrainInterception's multiplier, the
	// literal 7 in its own worked example at clientData.cpp:128.
	defaultTerrainCoef = 7.0
	// defaultRecvDistMult scales the whole effective radio distance. Missions
	// raise it to shrink every radio's reach at once.
	defaultRecvDistMult = 1.0
	// defaultObjectStrength is objectInterceptionStrength: how much each
	// obstacle between two players lowers the direct-speech cutoff, in Hz.
	defaultObjectStrength = 400.0
	// defaultHearingVolume is tf_globalVolume's own default, the literal 1.0
	// fnc_sendFrequencyInfo passes to getVariable — full hearing.
	defaultHearingVolume = 1.0
	// defaultVoiceVolume is tf_voiceVolume's default, likewise the 1.0 the addon
	// passes to getVariable — an unmodified speaking voice.
	defaultVoiceVolume = 1.0
)

// Object-occlusion filter constants, ported from clientData.cpp:53-76.
const (
	// occlusionBaseHz is the cutoff with a single obstacle's worth of strength
	// still to subtract — upstream's literal 2000.
	occlusionBaseHz = 2000.0
	// maxOccludingObjects is upstream's clamp: past five obstacles the filter
	// stops getting narrower.
	maxOccludingObjects = 5
	// occlusionFloorHz keeps the cutoff positive. With the default strength the
	// upstream arithmetic reaches exactly 0 Hz at five obstacles — its own source
	// flags that `//#TODO not happy with that..` — and a biquad at 0 Hz is
	// numerically degenerate rather than silent. 50 Hz is below the voiced range,
	// so it sounds like the total occlusion upstream was reaching for.
	occlusionFloorHz = 50.0
)

// occlusionCutoff is TFAR's object-interception filter frequency for a count of
// obstacles: 2000 − min(count,5)·strength, clamped positive (clientData.cpp:53-76).
// Returns 0 for "no occlusion", which is what an unobstructed line of sight
// reports and what the wire uses to mean "no filter".
func occlusionCutoff(count int, strength float64) float64 {
	if count <= 0 {
		return 0
	}
	if count > maxOccludingObjects {
		count = maxOccludingObjects
	}
	if hz := occlusionBaseHz - float64(count)*strength; hz > occlusionFloorHz {
		return hz
	}
	return occlusionFloorHz
}

// vehicleDesc is TFAR's vehicle descriptor, POS field 8. It identifies the
// vehicle a unit is in (or is signed on to over the external intercom), how much
// that vehicle isolates its occupants acoustically, and which intercom channel
// the unit is listening on.
type vehicleDesc struct {
	// id is netId of the vehicle, or the mission's TFAR_vehicleIDOverride. Two
	// vehicles sharing an override string share one intercom, which is how the
	// external_intercom addon puts a dismounted player on a vehicle's intercom.
	id string
	// isolation is the vehicle class's sound isolation, 0..1. Carried to the
	// client, which attenuates and low-passes direct speech through the hull;
	// intercom never reads it.
	isolation float64
	// turnedOut records that the isolation field was the literal "turnout".
	turnedOut bool
	// slot is the intercom channel, noIntercomSlot for none.
	slot int
}

// present reports whether this descriptor names a vehicle at all.
func (v vehicleDesc) present() bool { return v.id != "" && v.id != noVehicle }

// parseVehicleDesc parses POS field 8, porting clientData::setVehicleId
// (ts/src/clientData.hpp:349-371). ok is false when the descriptor is
// unparseable, which upstream treats as "keep what you had" rather than as a
// clear — its own comment is `return; //I don't listen to morons!!`.
//
// The fourth field is the unit's velocity, which TFAR uses to dead-reckon
// positions between updates (clientData.cpp:104-119). TBDSpeak does not
// extrapolate, so it is parsed only in the sense of being ignored.
func parseVehicleDesc(s string) (vehicleDesc, bool) {
	if s == noVehicle {
		return vehicleDesc{id: noVehicle, slot: noIntercomSlot}, true
	}
	f := strings.Split(s, vehicleFieldSep)
	if len(f) < 3 {
		return vehicleDesc{}, false
	}
	v := vehicleDesc{id: f[0], slot: noIntercomSlot}
	if f[1] == turnedOutIsolation {
		v.turnedOut = true
	} else {
		v.isolation, _ = parseFinite(f[1])
	}
	if slot, err := strconv.Atoi(strings.TrimSpace(f[2])); err == nil {
		v.slot = slot
	}
	return v, true
}

// intercomSettings is the listener's intercom configuration, resolved from the
// SETCFG keys TFAR pushes at mission start and whenever a CBA slider moves.
type intercomSettings struct {
	enabled bool
	volume  float64
	ducking float64
}

// intercomSettingsLocked reads the intercom keys out of s.config, applying
// TFAR's defaults for anything SETCFG has not sent yet.
//
// The lowered-headset factor is folded into the volume here rather than carried
// separately: it is a plain multiplier with no listener-side meaning, and
// resolving TFAR's arithmetic on this side of the bridge is the same rule that
// keeps the speaker-distance and antenna-range curves here (see
// speakerAudibleRange and speakerRadioData).
//
// s.mu must be held.
func (s *Session) intercomSettingsLocked() intercomSettings {
	ic := intercomSettings{
		enabled: true,
		volume:  defaultIntercomVolume,
		ducking: defaultIntercomDucking,
	}
	if v, ok := s.config["intercomEnabled"]; ok {
		ic.enabled = isTrue(v)
	}
	if v, ok := parseFinite(s.config["intercomVolume"]); ok && v > 0 {
		ic.volume = v
	}
	if v, ok := parseFinite(s.config["intercomDucking"]); ok {
		ic.ducking = v
	}
	if isTrue(s.config["headsetLowered"]) {
		ic.volume *= headsetLoweredGain
	}
	return ic
}

// spectatorSettings is the listener's spectator audibility configuration,
// resolved from the three SETCFG keys TFAR pushes for it. All three bind only
// while the local player is a spectator.
type spectatorSettings struct {
	muteOthers     bool
	hearFriendlies bool
	hearEnemies    bool
}

// spectatorSettingsLocked reads the spectator keys out of s.config, applying
// TFAR's own defaults (settings.hpp:20-31) for anything SETCFG has not sent yet
// — which hear everyone, so a mission that never sends them behaves as TFAR
// ships.
//
// Note the inversion on the last one. TFAR's wire key is the negative
// spectatorNotHearEnemies (default false, i.e. enemies *are* audible), and the
// CBA setting behind it is the positive TFAR_spectatorCanHearEnemyUnits, flipped
// on the way out (fnc_initCBASettings.sqf:288). Undoing that here keeps the
// double negative confined to this function, so nothing downstream has to
// reason about it.
//
// s.mu must be held.
func (s *Session) spectatorSettingsLocked() spectatorSettings {
	sp := spectatorSettings{hearFriendlies: true, hearEnemies: true}
	if v, ok := s.config["muteSpectators"]; ok {
		sp.muteOthers = isTrue(v)
	}
	if v, ok := s.config["spectatorCanHearFriendlies"]; ok {
		sp.hearFriendlies = isTrue(v)
	}
	if v, ok := s.config["spectatorNotHearEnemies"]; ok {
		sp.hearEnemies = !isTrue(v)
	}
	return sp
}

// objectStrengthLocked reads objectInterceptionStrength out of s.config. Unlike
// the terrain coefficients it arrives by SETCFG rather than in the FREQ tail,
// because it is a plugin setting rather than mission state.
//
// s.mu must be held.
func (s *Session) objectStrengthLocked() float64 {
	if v, ok := parseFinite(s.config["objectInterceptionStrength"]); ok && v > 0 {
		return v
	}
	return defaultObjectStrength
}

// speakerExpiry is how long the speaker list survives without being restated.
// TFAR replaces the whole set on every SPEAKERS command, so a speaker switched
// out of speaker mode disappears on the next one — but if the addon simply
// stops sending once the set empties, nothing else would ever clear it.
// Deliberately generous: the send cadence is unknown, and expiring a live
// speaker is worse than holding a stale one for a moment.
const speakerExpiry = 30 * time.Second

// unit is the last known state of one player, as reported by TFAR's POS
// command (plus the KILLED event). TFAR offers three signals about a unit's
// liveness, and they arrive at very different speeds — see aliveLocked.
type unit struct {
	pos vec3
	dir float64 // heading in degrees, clockwise from north
	// hasDir is whether dir is a facing the addon reported. 0.9.12 sends a view
	// angle only for the local player and 0 for everyone else, and a 0 taken at
	// its word is a unit facing due north — handed the voice cone's inner boost
	// by every listener on that side of them.
	hasDir bool
	// voiceVolume is POS field 10, TFAR's tf_voiceVolume: a linear gain on this
	// unit's direct speech, 1 unaffected. TFAR documents it as a public API
	// variable, and 0 — total silence — is how a mod or a mission script mutes
	// someone's voice without killing them.
	//
	// So, like Session.hearingVolume and unlike every other number here, 0 is a
	// value rather than "absent": handlePOS has to seed the fallback explicitly
	// rather than letting a failed parse leave the Go zero value, or a deliberate
	// mute reads as one.
	voiceVolume float64
	// canSpeak is POS field 4. TFAR computes it as
	//   (eyeDepth > 0 || isolatedInVehicle) && (alive unit || isSpectating)
	// so it drops the instant a unit dies, at the POS rate (~10 Hz per unit).
	// It is also false for a unit whose head is underwater.
	canSpeak bool
	// useSW, useLR and useDD are POS fields 5, 6 and 7: TFAR's canUseSWRadio,
	// canUseLRRadio and canUseDDRadio. Above water all are true; below it,
	// a short-wave or long-range set works only inside an isolated vehicle
	// or while the unit can breathe (fnc_canUseSWRadio.sqf and siblings),
	// and a diver set works only under water. They gate what this unit can
	// transmit on and, for the local player, what they can receive on, and
	// decide whether a submerged short-wave transmission is re-routed to the
	// diver band (clientData.cpp:164-171). useKnown says a POS has set them;
	// until one has, everything is usable, which is the above-water case.
	useSW, useLR, useDD bool
	useKnown            bool
	// spectator is POS field 12, TFAR_forceSpectator. It is *not* set on death:
	// TFAR only clears it on respawn, and the mission (or TFAR's spectator
	// display handler) sets it, typically seconds after the kill.
	spectator bool
	// enemy is POS field 13: whether this unit is on a side hostile to us. The
	// addon evaluates it only for a remote unit while *we* are spectating, and
	// sends false otherwise (fnc_preparePositionCoordinates.sqf:92-95) — which
	// costs nothing, because the only thing that reads it is the spectator
	// hearing rules, which likewise bind only while we spectate.
	enemy bool
	// killed latches on TFAR's KILLED event, which fires from a per-unit Arma
	// "Killed" event handler the moment the unit dies. Cleared when a POS shows
	// the unit can speak and is not spectating — by TFAR's own formula that
	// implies `alive unit`, which is how a respawn lifts the latch.
	killed bool
	// vehicle is POS field 8, TFAR's vehicle descriptor. It drives the intercom
	// match; its isolation drives direct-speech attenuation on the client (A3).
	vehicle vehicleDesc
	// terrainInt is POS field 9: 0 when the line of sight to this unit is clear,
	// otherwise the height in metres — binary-searched between 10 and 250 by
	// TFAR_fnc_calcTerrainInterception — at which the midpoint clears the terrain
	// from both ends. It lengthens the *radio* distance (effectiveRadioDistance).
	//
	// terrainInt and objectInt are mutually exclusive by construction: the addon
	// computes one or the other depending on whether the unit is a near or a far
	// player, and leaves the unused one at 0
	// (fnc_preparePositionCoordinates.sqf). Near is TF_max_voice_volume+40, about
	// 100 m — inside that, radio range is not what limits you and terrain is not
	// measured; outside it, direct speech cannot reach and obstacles are not
	// counted. Far players also update far more slowly (every
	// TFAR_FAR_PLAYER_UPDATE_TIME, 3.5 s, against every tick for near ones), so a
	// terrain value is allowed to be several seconds stale.
	terrainInt int
	// objectInt is POS field 11: how many voice-blocking objects sit between us
	// and this unit, counted by lineIntersectsSurfaces. It muffles and shortens
	// *direct speech* only. See terrainInt for why the two never both apply.
	objectInt int
	lastSeen  time.Time
	// lastSweep is Session.sweep when this unit was last reported, and is what
	// decides on 0.9.12 that it has died. Only that dialect reads it; see
	// deadUnitsLocked for why a sweep count and not a clock.
	lastSweep int
}

// newUnit is the only way to make one, for the reason NewSession exists:
// voiceVolume's default is 1 and its zero value means total silence, so a bare
// &unit{} is a muted player rather than an empty one.
func newUnit() *unit { return &unit{voiceVolume: defaultVoiceVolume} }

// alive reports whether the unit counts as a living player for the voice model.
func (u *unit) alive() bool { return !u.killed && !u.spectator }

// Session aggregates the latest TFAR data and the values cached from the
// TBDSpeak bridge. Guarded by mu; updated from Arma's calling threads and
// read by the bridge worker.
type Session struct {
	mu sync.Mutex

	config    map[string]string
	selfNick  string
	alive     bool
	speakDist float64
	// waves is the sea state from FREQ, 0..1; see freqFields.waves.
	waves  float64
	units  map[string]*unit
	radios []radioInfo // monitored radios (frequency + kind + stereo)
	// tangents are the push-to-talks currently held, keyed by radio kind.
	//
	// Keyed by kind rather than by radio, because the kind is what TFAR's
	// keybinds are: one tangent per kind, and the verb (TANGENT / TANGENT_LR)
	// names which. Keying by radio identity instead would strand an entry if the
	// player switched active radio mid-hold and the release named the new one;
	// with a kind-keyed map a release always clears exactly the slot its own
	// keybind opened. The radio's identity rides in the value, where it is used
	// for matching and cannot leak a stuck transmission.
	//
	// Allocated lazily, like towers.
	tangents map[string]tangent
	// lastAttribution is the last line logAttributionLocked emitted per radio
	// kind, so a held key logs the radio it was attributed to once rather than
	// 13 times a second. See logAttributionLocked for why this is logged at all.
	lastAttribution map[string]string
	// radioSubtypes maps a radio classname to TFAR's effect family for it
	// (digital / digital_lr / airborne / phone), learned from TANGENT tails.
	//
	// It has to be a side table rather than a field on radioInfo because the two
	// facts arrive on different verbs and at different rates: FREQ carries the
	// classname and rebuilds s.radios wholesale every couple of seconds, while
	// the subtype only ever appears on a TANGENT. Keyed by classname, so keying
	// one radio also themes an identical set the player has never keyed. Bounded
	// by the models a player carries; cleared with the mission.
	radioSubtypes map[string]string
	// towers are the mission's radio towers, keyed by the netID TFAR identifies
	// them with. Allocated lazily by handleTowerAdd so the two places that build
	// an Session do not have to be kept in step.
	towers map[string]tower
	// speakers are the radios currently in speaker mode, keyed by radio id.
	// Unlike towers this is full state: TFAR replaces its whole set on every
	// SPEAKERS command, so we do too, and speakersSeen expires a set that stops
	// being restated.
	speakers     map[string]speakerRadio
	speakersSeen time.Time
	// speakerDist is TFAR's TF_speakerDistance, from the FREQ tail.
	speakerDist float64
	// terrainCoef and recvDistMult are the other two propagation numbers in the
	// FREQ tail (fields 7 and 9). Both scale the effective radio distance; see
	// effectiveRadioDistance in internal/gamevoice.
	terrainCoef  float64
	recvDistMult float64
	// hearingVolume is TFAR's tf_globalVolume (FREQ field 8): how well the local
	// unit can hear, 1 being unaffected and 0 stone deaf. ACE owns it in practice
	// — ace_common_fnc_setHearingCapability writes it from earplugs, hearing
	// protection, unconsciousness and blast deafness — and TFAR documents it as a
	// public API variable that other mods and mission scripts may drive too.
	//
	// Unlike every other number in this struct, 0 is a meaningful value rather
	// than "absent", so this one cannot lean on the zero value: NewSession has
	// to seed it with 1 or the first frames of every mission are silent.
	hearingVolume float64

	// dialect is which TFAR is talking to us, latched by noteDialect off the
	// first command that gives it away. See legacy.go.
	dialect dialect
	// sweep counts 0.9.12's complete player-update passes, off its VERSION
	// message. See deadUnitsLocked.
	sweep int
	// addonVersion is TF_ADDON_VERSION as 0.9.12 states it in its VERSION hello.
	// 1.0 never sends its own version, so this stays empty there.
	addonVersion string

	// speaking is who the client last reported as audibly talking, keyed by
	// in-game name; it answers IS_SPEAKING and, on 0.9.12, the POS reply that
	// drives lip sync. Refreshed by SetSpeaking on every state tick.
	speaking map[string]bool
	// receiving is who the client is currently hearing over a radio, by
	// in-game name: the second IS_SPEAKING digit, which TFAR_isReceiving and
	// ai_hearing's fnc_OnRadioReceive read. Refreshed with speaking.
	receiving map[string]bool
	// answers supplies the live client facts TS_INFO asks for. Nil until the
	// driver sets one, which answers with empty strings — what TFAR shows for
	// "not connected" anyway.
	answers Answers

	sessionActive bool
	missionEnded  bool

	// lastCmd is when Arma last called the extension, for diagnostics.
	lastCmd time.Time
	// ranTick is the last time Tick ran, so the debug view can tell a stalled
	// scheduler from a stalled game.
	ranTick time.Time
	// lastGameData is when POS or FREQ last arrived. Both are driven by
	// per-frame handlers that TFAR gates on `getClientStateNumber == 10`, so
	// they flow only while a mission is actually running — unlike TS_INFO or
	// SETCFG, which the settings UI and config refreshes can send from the
	// lobby. This is what "a mission is running" means to the bridge.
	lastGameData time.Time
	// rejoinBlockedUntil stops us re-entering game mode on the same data that
	// just took us out of it. MISSIONEND arrives while position updates are
	// still draining, so without this we leave, immediately rejoin on that
	// trailing data, and then leave again once it dries up — the client visibly
	// bounces between the radio channel and the player's own channel. Lifted as
	// soon as game data stops, so the next mission joins normally, and in any
	// case after rejoinLatchMax: see that constant for why the deadline matters.
	rejoinBlockedUntil time.Time

	cmdCounts map[string]int // diagnostics: how many of each verb Arma sent
	// unknownSeen records the verbs noteUnknown has already logged.
	unknownSeen map[string]bool
	// Diagnostic dump bookkeeping; see trace.go.
	rawLogged        map[string]bool
	traceLast        map[string]uint64
	lastRadioPayload string
	radioDumps       int
	// prevRunning and prevBlocked are what Tick last logged for the two
	// conditions that gate joining, so a session that never enters game mode
	// can be diagnosed from the log without it repeating every tick.
	prevRunning, prevBlocked bool

	// wake lets a tangent edge post state immediately instead of waiting out the
	// rest of the 75 ms tick. The client opens the microphone off this state, so
	// a tick's delay on key-down clips the first syllable of every transmission.
	// Buffered 1 and signalled only on an actual edge, so the worst a key can do
	// is add one post — and a send that would block is dropped, because a tick
	// already pending will carry the same state anyway.
	wake chan struct{}

	// Logf receives the lines the parser considers worth a human's attention:
	// the dialect decision, a config key landing, a tangent's attribution, a
	// player going quiet on 0.9.12. Nil discards them. Called with s.mu held in
	// places, so it must not call back into the Session.
	Logf func(format string, args ...any)
	// Tracer receives raw-command diagnostics; see Tracer. Nil discards them.
	Tracer Tracer
}

// maxEntries bounds every table keyed by a string the extension sent: units,
// verbs, radio classes, towers, speakers. Each used to grow with whatever
// arrived, bounded only by the 1 MiB frame, so a chatty or hostile local
// extension grew the client's memory for the life of the session. A key
// already present is always accepted; a new one past the cap is dropped.
const maxEntries = 1024

// maxRadiosPerList bounds the radios in one FREQ list and the frequencies on
// one speaker. It is the server's own bound on a radio list (maxRadioEntries),
// so nothing past it would be relayed anyway.
const maxRadiosPerList = 64

// maxConfigValue is the longest SETCFG value kept. The longest real ones are a
// channel name and its password.
const maxConfigValue = 1024

// knownConfig is every SETCFG key this package reads. Only these are stored:
// the keys are the peer's strings, and a table that kept whatever arrived grew
// without limit, while one merely capped in size could be filled with junk
// before the real keys came.
var knownConfig = map[string]bool{
	"serious_channelName": true, "serious_channelPassword": true,
	"intercomEnabled": true, "intercomVolume": true, "intercomDucking": true,
	"headsetLowered": true, "muteSpectators": true,
	"spectatorCanHearFriendlies": true, "spectatorNotHearEnemies": true,
	"objectInterceptionStrength": true, "noAutomoveSpectator": true,
	"full_duplex": true, "voiceCone": true, "tangentReleaseDelay": true,
}

// roomFor reports whether k may be added to m under maxEntries.
func roomFor[K comparable, V any](m map[K]V, k K) bool {
	if _, ok := m[k]; ok {
		return true
	}
	return len(m) < maxEntries
}

// NewSession builds a Session with the settings that have a meaningful
// non-zero default already applied, so the propagation model behaves like TFAR
// from the first POS rather than from the first FREQ.
func NewSession() *Session {
	return &Session{
		config:       map[string]string{},
		units:        map[string]*unit{},
		speaking:     map[string]bool{},
		receiving:    map[string]bool{},
		cmdCounts:    map[string]int{},
		terrainCoef:  defaultTerrainCoef,
		recvDistMult: defaultRecvDistMult,
		// Not defaultable from the zero value — see Session.hearingVolume.
		hearingVolume: defaultHearingVolume,
		wake:          make(chan struct{}, 1),
	}
}

// signalWake asks the bridge worker to post state now rather than on the next
// tick. Non-blocking, so it is safe to call with s.mu held — which every caller
// does, since they are all deciding on a state change they just made.
func (s *Session) signalWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Handle folds one callExtension string into the session and returns the reply
// Arma reads synchronously. now is when the command was observed.
//
// The string is TFAR's, verbatim: the trailing '~' the 1.0 addon puts on its
// fire-and-forget calls is part of the evidence sniffDialect reads, so a caller
// must not strip it. Async commands are answered "OK" here regardless — the
// extension has already told Arma that by the time the command arrives, and the
// value is returned so a caller with a synchronous path (0.9.12 has nothing
// else) can pass it straight through.
//
// Every verb is counted, and one nobody here recognises is counted under its
// own name and otherwise ignored: a future TFAR that sends something new must
// not be able to break the ones it still sends.
func (s *Session) Handle(raw string, now time.Time) string {
	if raw == "" {
		return ""
	}
	fields := strings.Split(strings.TrimSuffix(raw, "~"), "\t")
	verb := fields[0]
	// Before anything is parsed: which TFAR sent it decides how several of these
	// verbs are laid out, and the answer is in the message itself.
	legacy := s.noteDialect(raw, fields) == dialectLegacy
	s.mu.Lock()
	if roomFor(s.cmdCounts, verb) {
		s.cmdCounts[verb]++
	}
	s.lastCmd = now
	s.mu.Unlock()
	switch verb {
	case "POS":
		if legacy {
			s.handlePOSLegacy(fields, now)
			// 0.9.12 reads this reply: anything but these three words becomes a
			// red hint over the player's screen. See posReply.
			if len(fields) > 1 {
				return s.posReply(fields[1])
			}
			return "OK"
		}
		s.handlePOS(fields, now)
	case "FREQ":
		if legacy {
			s.handleFREQLegacy(fields, now)
			break
		}
		s.handleFREQ(fields, now)
	case "TANGENT", "TANGENT_LR", "TANGENT_DD":
		s.handleTangent(fields, now)
	case "VERSION":
		s.handleVersion(fields) // 0.9.12's hello; 1.0 has no such verb
	case "SETCFG":
		s.handleSetCfg(fields)
	case "DFRAME":
		return s.dframe()
	case "IS_SPEAKING":
		if legacy {
			// 0.9.12 asks about one unit and compares the answer to a word
			// (fn_isSpeaking.sqf:21), where 1.0 splits two digits per unit.
			if len(fields) > 1 {
				return s.speakingReply(fields[1])
			}
			return "NOT_SPEAKING"
		}
		return s.isSpeaking(fields[1:], false)
	case "IS_SPEAKING_BULK":
		return s.isSpeaking(fields[1:], true)
	case "TS_INFO":
		return s.tsInfo(fields)
	case "KILLED":
		s.handleKilled(fields)
	case "RELEASE_ALL_TANGENTS":
		s.handleReleaseAllTangents(fields)
	case "MISSIONEND":
		s.endMission()
	case "RadioTwrAdd":
		s.handleTowerAdd(fields)
	case "RadioTwrDel":
		s.handleTowerDel(fields)
	case "SPEAKERS":
		s.handleSpeakers(fields, now)
	case "TRACK":
		// TFAR's own piwik analytics, which both versions send and TBDSpeak
		// forwards nowhere. Named here rather than left to fall through, so it
		// reads as dropped on purpose.
	default:
		s.noteUnknown(verb, fields)
	}
	return "OK"
}

// noteUnknown logs a verb this parser has no handler for, once per verb per
// session. The count under its own name is kept by Handle either way, so the
// debug view shows it too.
func (s *Session) noteUnknown(verb string, f []string) {
	s.mu.Lock()
	if s.unknownSeen == nil {
		s.unknownSeen = map[string]bool{}
	}
	seen := s.unknownSeen[verb]
	if roomFor(s.unknownSeen, verb) {
		s.unknownSeen[verb] = true
	} else {
		seen = true // past the cap nothing more is logged either
	}
	s.mu.Unlock()
	if !seen {
		s.logf("unknown verb %q (%d fields), ignored", verb, len(f))
	}
	s.logRawOnce(verb, f)
}

// Answers supplies the live client facts that TFAR queries synchronously with
// TS_INFO. The driver sets it once; the Session never caches the values.
type Answers interface {
	// ChannelName is the name of the channel the client is in, or "" when it
	// is not connected to a server. TFAR compares it against its configured
	// radio channel to warn the player they are in the wrong one — which is why
	// it has to be answered from live state in *and* out of a mission.
	ChannelName() string
	// ServerName is the connected server's display name, or "".
	ServerName() string
	// ServerUID is a stable identity for the connected server, or "": the
	// fingerprint of the certificate the client pinned, since the name is a
	// setting an operator may change.
	ServerUID() string
	// ChannelID is the id of the channel the client is in, as decimal text,
	// or "" when it is not connected.
	ChannelID() string
	// Version is what TS_INFO VERSION reports: the extension's own version
	// string, which the link learned from its hello.
	Version() string
}

// SetAnswers installs the source for TS_INFO replies.
func (s *Session) SetAnswers(a Answers) {
	s.mu.Lock()
	s.answers = a
	s.mu.Unlock()
}

// logf hands a line to Logf, if there is one.
func (s *Session) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// posFields is one POS message decoded out of whichever dialect carried it, so
// that the state update it drives can be written once. The two field maps are
// handlePOS (TFAR 1.0) and handlePOSLegacy (0.9.12).
type posFields struct {
	name string
	pos  vec3
	dir  float64
	// selfOnlyDir marks a dialect whose dir field is real only in a POS about
	// the local player (0.9.12); about anybody else it is a placeholder 0.
	selfOnlyDir bool
	// vehicle is the raw descriptor token; applyPOS keeps the last good one when
	// this will not parse.
	vehicle  string
	canSpeak bool
	// useSW, useLR and useDD are TFAR's canUseSWRadio / canUseLRRadio /
	// canUseDDRadio for the unit, false under water; see unit.useSW.
	useSW, useLR, useDD bool
	spectator           bool
	enemy               bool
	terrainInt          int
	objectInt           int
	voiceVolume         float64
	// selfDir is the local player's own heading, carried by a POS about somebody
	// else. Only 0.9.12 restates it that way; see handlePOSLegacy.
	selfDir    float64
	hasSelfDir bool
}

// POS<TAB>name<TAB>[x,y,z]<TAB>dir<TAB>canSpeak<TAB>useSW<TAB>useLR<TAB>useDD
//
//	<TAB>vehicle<TAB>terrainInt<TAB>voiceVolume<TAB>objectInt<TAB>spec<TAB>enemy
func (s *Session) handlePOS(f []string, now time.Time) {
	s.logRawOnce("POS", f)
	// Keyed per unit, and traced ahead of the length guard: a POS too short to act
	// on is exactly the kind of thing the trace exists to show.
	if len(f) > 1 {
		s.logTraceOnChange("POS/"+f[1], f)
	}
	if len(f) < 11 {
		return
	}
	// Absent or unparseable falls back to unity; an explicit 0 does not. TFAR
	// documents tf_voiceVolume as a public API variable and 0 is how a mod or a
	// mission silences a unit's direct speech, so folding it in with "not
	// supplied" turns a deliberate mute into full volume. Negatives are nobody's
	// intent and take the fallback.
	vv := defaultVoiceVolume
	if v, ok := parseFinite(f[10]); ok && v >= 0 {
		vv = v
	}
	s.applyPOS(posFields{
		name:     f[1],
		pos:      parseVec(f[2]),
		dir:      parseHeading(f[3]),
		vehicle:  f[8],
		canSpeak: isTrue(f[4]),
		useSW:    isTrue(f[5]),
		useLR:    isTrue(f[6]),
		useDD:    isTrue(f[7]),
		// f[12] is TFAR's isSpectator flag (TFAR_forceSpectator) and f[13]
		// whether the unit is hostile to us. Fields 9 and 11 are the propagation
		// pair: both sit past the len < 11 guard's reach, and both are absent
		// from a trimmed message, so they are read defensively and left at 0 —
		// "clear line of sight". A unit reports at most one of them; see the
		// fields on unit for why.
		spectator:   len(f) > 12 && isTrue(f[12]),
		enemy:       len(f) > 13 && isTrue(f[13]),
		terrainInt:  atoiField(f, 9),
		objectInt:   atoiField(f, 11),
		voiceVolume: vv,
	}, now)
}

// applyPOS folds one decoded position update into the unit table.
func (s *Session) applyPOS(p posFields, now time.Time) {
	s.noteGameData(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.units[p.name]
	if u == nil {
		if !roomFor(s.units, p.name) {
			return
		}
		u = newUnit()
		s.units[p.name] = u
	}
	pos, dir := p.pos, p.dir
	hasDir := !p.selfOnlyDir || p.name == s.selfNick
	// For spectators TFAR reports the *local* camera position
	// (fnc_defaultPositionCoordinates), so a remote spectator would otherwise
	// snap onto us — keep their last live position instead. Self stays on the
	// reported camera position (free-cam).
	if p.spectator && p.name != s.selfNick {
		pos, dir, hasDir = u.pos, u.dir, u.hasDir
	}
	// A unit that can speak and is not spectating must be alive: TFAR computes
	// canSpeak as (...) && (alive unit || isSpectating). That is the only signal
	// we get that a killed unit has respawned, so it lifts the KILLED latch.
	//
	// On 0.9.12 canSpeak carries no such implication — there it is only "head
	// above water" (fn_canSpeak.sqf) — but the message arriving at all does: that
	// addon reports nobody but living non-spectators, so a POS *is* the proof of
	// life. Reading canSpeak there instead would strand a diver who respawned
	// underwater, latched dead for the rest of the mission.
	if s.dialect == dialectLegacy || (p.canSpeak && !p.spectator) {
		u.killed = false
	}
	u.pos, u.dir, u.hasDir, u.voiceVolume = pos, dir, hasDir, p.voiceVolume
	u.canSpeak, u.spectator, u.enemy = p.canSpeak, p.spectator, p.enemy
	u.useSW, u.useLR, u.useDD, u.useKnown = p.useSW, p.useLR, p.useDD, true
	u.terrainInt, u.objectInt = p.terrainInt, p.objectInt
	// An unparseable descriptor leaves the last one standing, as TFAR does — it
	// is a dropped update, not a report of having left the vehicle.
	if v, ok := parseVehicleDesc(p.vehicle); ok {
		u.vehicle = v
	}
	u.lastSeen, u.lastSweep = now, s.sweep
	// A heading that rode somebody else's message belongs to us, not to them.
	if p.hasSelfDir && s.selfNick != "" && s.selfNick != p.name {
		if self := s.units[s.selfNick]; self != nil {
			self.dir, self.hasDir = p.selfDir, true
		}
	}
}

// KILLED<TAB>name
//
// TFAR fires this from a per-unit Arma "Killed" event handler the instant the
// unit dies (fnc_sendPlayerKilled.sqf). It is the fastest death signal there is
// — everything else has to wait for the next POS or FREQ — so it is what stops
// a dead player being heard immediately.
func (s *Session) handleKilled(f []string) {
	if len(f) < 2 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only latch units POS has actually reported. Inventing one here would put a
	// dead player at [0,0,0] in the debug table until it expires, and TFAR sends
	// KILLED for units we never track (AI, units that died before we saw them).
	if u := s.units[f[1]]; u != nil {
		u.killed = true
		u.canSpeak = false
	}
	if f[1] == s.selfNick {
		s.alive = false
		if len(s.tangents) > 0 {
			clear(s.tangents) // the dead do not transmit, on any radio
			s.signalWake()
		}
	}
}

// RELEASE_ALL_TANGENTS<TAB>name
//
// Sent by TFAR whenever a unit's transmissions must stop — including from
// fnc_sendPlayerKilled and fnc_forceSpectator. Without it, dying while keying
// leaves us transmitting for the rest of the mission.
func (s *Session) handleReleaseAllTangents(f []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(f) > 1 && f[1] != s.selfNick {
		return // a remote unit's tangents; we only track our own
	}
	if len(s.tangents) > 0 {
		clear(s.tangents)
		s.signalWake()
	}
}

// freqFields is one FREQ message decoded out of whichever dialect carried it.
// See handleFREQ (TFAR 1.0) and handleFREQLegacy (0.9.12).
type freqFields struct {
	radios    []radioInfo
	alive     bool
	speakDist float64
	nick      string
	// waves is the sea state, 0..1 (TFAR's wavesLevel, FREQ field 6 on 1.0 and
	// 8 on 0.9.12): rough water shortens every diver radio.
	waves float64
	tail  freqTail
}

// freqTail is the run of propagation numbers at the end of a FREQ message.
type freqTail struct {
	terrainCoef   float64
	hearingVolume float64
	recvDistMult  float64
	speakerDist   float64
}

// freqTailIdx says where in a FREQ message that run begins, which is the one
// thing about it that moves between dialects: 0.9.12 puts the diver radio's
// frequency and volume ahead of it, pushing every one of them two along.
type freqTailIdx struct{ terrainCoef, hearingVolume, recvDistMult, speakerDist int }

var (
	modernFreqTail = freqTailIdx{terrainCoef: 7, hearingVolume: 8, recvDistMult: 9, speakerDist: 10}
	legacyFreqTail = freqTailIdx{terrainCoef: 9, hearingVolume: 10, recvDistMult: 12, speakerDist: 13}
)

// readFreqTail reads those numbers, each falling back to its default when the
// field is absent, unreadable, or outside the range it can mean anything in.
//
// A short FREQ therefore simply leaves the defaults in place, so a trimmed
// message still works.
func readFreqTail(f []string, idx freqTailIdx) freqTail {
	t := freqTail{
		terrainCoef:   defaultTerrainCoef,
		hearingVolume: defaultHearingVolume,
		recvDistMult:  defaultRecvDistMult,
		speakerDist:   defaultSpeakerDistance,
	}
	if c, ok := floatField(f, idx.terrainCoef); ok && c >= 0 {
		t.terrainCoef = c
	}
	// Accepted from zero, unlike its neighbours: 0 is total deafness and a real
	// thing ACE asks for, so only a negative — which no caller can mean — falls
	// back. Nothing clamps the top end either, matching upstream: TFAR applies
	// whatever it is given (plugin.cpp:731), and a mission is entitled to push
	// past unity.
	if v, ok := floatField(f, idx.hearingVolume); ok && v >= 0 {
		t.hearingVolume = v
	}
	if m, ok := floatField(f, idx.recvDistMult); ok && m > 0 {
		t.recvDistMult = m
	}
	if d, ok := floatField(f, idx.speakerDist); ok && d > 0 {
		t.speakerDist = d
	}
	return t
}

// FREQ<TAB>swRadios<TAB>lrRadios<TAB>alive<TAB>speakDist<TAB>nickname<TAB>...
//
// The tail past the nickname carries waves (6), the terrain coefficient (7),
// globalVolume (8), receivingDistanceMultiplicator (9) and finally
// TF_speakerDistance (10) — fnc_sendFrequencyInfo's format string, parsed on
// TFAR's side at task_force_radio.hpp:65-70. Four have consumers now:
// speakerDistance for speaker-mode radios, the terrain pair for the effective
// radio distance, and globalVolume for how well we can hear at all. `waves` is
// read too, for how far a diver's set carries.
func (s *Session) handleFREQ(f []string, now time.Time) {
	s.logRadiosOnChange(f)
	s.logTraceOnChange("FREQ", f)
	if len(f) < 6 {
		return
	}
	speak, _ := parseFinite(f[4])
	s.applyFREQ(freqFields{
		radios:    append(parseRadios(f[1], "sw"), parseRadios(f[2], "lr")...),
		alive:     f[3] == "true",
		speakDist: speak,
		nick:      f[5],
		waves:     wavesField(f, 6),
		tail:      readFreqTail(f, modernFreqTail),
	}, now)
}

// applyFREQ folds one decoded frequency update into the local player's state.
func (s *Session) applyFREQ(q freqFields, now time.Time) {
	s.noteGameData(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.radios = q.radios
	s.alive = q.alive
	s.speakDist = q.speakDist
	s.selfNick = q.nick
	s.waves = q.waves
	s.terrainCoef = q.tail.terrainCoef
	s.hearingVolume = q.tail.hearingVolume
	s.recvDistMult = q.tail.recvDistMult
	s.speakerDist = q.tail.speakerDist
}

// atoiField reads a whole-number field, returning 0 when it is absent or
// unparseable. TFAR sends these through parseArmaNumberToInt, which is equally
// forgiving.
func atoiField(f []string, i int) int {
	if i >= len(f) {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(f[i]))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// floatField reads an optional numeric field from a tab-split command, reporting
// whether it was present and parseable.
func floatField(f []string, i int) (float64, bool) {
	if i >= len(f) {
		return 0, false
	}
	return parseFinite(f[i])
}

// parseFinite is how every number in this package is read: trimmed, and with
// NaN and ±Inf refused. strconv.ParseFloat accepts "NaN" and "Inf" with a nil
// error, and nothing TFAR sends is either — but whatever is on the other end
// of the extension link can send them, and a NaN that reached the reception
// model would crash the client. A refused value is treated like
// any other unreadable field.
func parseFinite(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// TANGENT[_LR]<TAB>PRESSED|RELEASED<TAB><frequency><code><TAB><range><TAB><subtype><TAB><classname>
//
// Everything past the range is read from TFAR's format string rather than from a
// capture: the subtype is what selects the receive effect upstream
// (PTTDelayArguments::stringToSubtype, plugin.cpp:115) and the classname names
// the radio that fired. Neither offset is load-bearing — the classname only
// breaks ties matchKeyedRadio cannot break otherwise, and the subtype only
// picks a squelch profile the client can resolve from the kind anyway, so a
// wrong or absent one costs nothing but a generic click. Do not promote either
// to a required field without a capture.
//
// Dumped per (verb, edge) rather than per verb: keying on the verb alone means
// the log only ever holds a PRESSED, since that is always the first of the pair,
// and the RELEASED tail — the one that decides whether a release can be
// attributed to a radio at all — stays unobservable. TANGENT and TANGENT_LR are
// kept apart because they take different code paths in the addon and may not
// carry the same tail.
func (s *Session) handleTangent(f []string, now time.Time) {
	if len(f) < 2 {
		s.logRawOnce(f[0], f)
		return
	}
	s.logRawOnce(f[0]+"/"+f[1], f)
	if len(f) < 3 {
		return
	}
	// With TFAR_volumeModifier_forceSpeech enabled, yelling or whispering fires a
	// synthetic tangent on this pseudo-frequency to force the direct-speech path
	// (fnc_onSpeakVolumeModifierPressed.sqf). It is not a radio — relaying it
	// would advertise a transmission on a frequency nobody can monitor.
	if f[2] == directSpeechFreq {
		return
	}
	// TANGENT_LR keys a long-range radio, TANGENT_DD a diver one, plain
	// TANGENT a short-wave set (which a submerged sender's buildState may
	// still route to the diver band).
	kind := "sw"
	switch f[0] {
	case "TANGENT_LR":
		kind = "lr"
	case "TANGENT_DD":
		kind = "dd"
	}
	var rng float64
	if len(f) > 3 {
		rng, _ = parseFinite(f[3])
	}
	var subtype, class string
	if len(f) > 4 {
		subtype = strings.TrimSpace(f[4])
	}
	if len(f) > 5 {
		class = strings.TrimSpace(f[5])
	}
	s.mu.Lock()
	// Remember the model's effect family whether this is a press or a release:
	// FREQ never carries it, so this verb is the only place it is ever learned.
	if class != "" && subtype != "" {
		if s.radioSubtypes == nil {
			s.radioSubtypes = map[string]string{}
		}
		if roomFor(s.radioSubtypes, class) {
			s.radioSubtypes[class] = subtype
		}
	}
	was, had := s.tangents[kind]
	if f[1] == "PRESSED" {
		if s.tangents == nil {
			s.tangents = map[string]tangent{}
		}
		if roomFor(s.tangents, kind) {
			s.tangents[kind] = tangent{freq: f[2], rng: rng, kind: kind, class: class, subtype: subtype}
		}
	} else {
		// Only this kind's slot. Releasing the short-wave key must not clear a
		// long-range transmission the player is still holding — which is what a
		// single shared "am I keying" flag did, and why keying two radios at once
		// used to end as soon as either key came up.
		if delay := s.releaseDelayLocked(); delay == 0 {
			delete(s.tangents, kind)
		} else if had && was.until.IsZero() {
			// Ended by dropReleasedLocked, or taken back by the next press.
			was.until = now.Add(delay)
			s.tangents[kind] = was
		}
	}
	// Wake on a real change only: TFAR repeats an identical PRESSED while the key
	// is down, and a RELEASED for a tangent we never saw pressed is a no-op.
	if t, still := s.tangents[kind]; still != had || t != was {
		s.signalWake()
	}
	s.mu.Unlock()
}

// maxReleaseDelay is the end of TFAR's own slider for the setting.
const maxReleaseDelay = 500 * time.Millisecond

// releaseDelayLocked is TFAR_tangentReleaseDelay, sent in milliseconds: how
// long a radio goes on transmitting after its key is let go. 0 unless set, as
// upstream (settings.hpp:22). s.mu must be held.
func (s *Session) releaseDelayLocked() time.Duration {
	ms, ok := parseFinite(s.config["tangentReleaseDelay"])
	if !ok || !(ms > 0) {
		return 0
	}
	return time.Duration(min(ms, float64(maxReleaseDelay.Milliseconds())) * float64(time.Millisecond))
}

// dropReleasedLocked ends the transmissions whose key was let go and whose
// release delay is over. s.mu must be held.
func (s *Session) dropReleasedLocked(now time.Time) {
	for kind, t := range s.tangents {
		if !t.until.IsZero() && !now.Before(t.until) {
			delete(s.tangents, kind)
		}
	}
}

// voiceConeLocked is TFAR_voiceCone: whether somebody is louder in front of
// their face than behind it. On unless a mission turns it off. s.mu must be
// held.
func (s *Session) voiceConeLocked() bool {
	v, ok := s.config["voiceCone"]
	return !ok || isTrue(v)
}

// RadioTwrAdd<TAB>netID;range;[x,y,z]<LF>netID;range;[x,y,z]…
//
// TFAR's antennas addon registers every tower on each client from an InitPost
// event handler, so this arrives once per tower per mission — batched, because
// the addon collects them and sends one call where it can.
//
// Deliberately does not call noteGameData: lastGameData is what gameRunning
// means, and towers register while the player may still be in the lobby.
// Counting them would pull the client into the radio channel before the mission
// has started.
func (s *Session) handleTowerAdd(f []string) {
	// Ported from the addon sources rather than from a capture, so dump the
	// first one: if a mission shows RadioTwrAdd in the periodic summary while no
	// antennas reach the payload, this line is the difference between the record
	// separator being wrong and the verb never arriving.
	s.logRawOnce("RadioTwrAdd", f)
	if len(f) < 2 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.towers == nil {
		s.towers = map[string]tower{}
	}
	for _, rec := range strings.Split(f[1], "\n") {
		p := strings.Split(strings.TrimSpace(rec), ";")
		if len(p) != 3 || p[0] == "" {
			continue
		}
		// A tower with no usable range is inert rather than defaulted: TFAR has
		// no default either, and inventing one would give a misconfigured
		// mission silent global coverage.
		rng, ok := parseFinite(p[1])
		if !ok || rng <= 0 {
			continue
		}
		// Keyed by netID, so TFAR re-registering a tower updates it in place.
		if !roomFor(s.towers, p[0]) {
			continue
		}
		s.towers[p[0]] = tower{pos: parseVec(p[2]), rng: rng}
	}
}

// RadioTwrDel<TAB>netID<LF>netID…
func (s *Session) handleTowerDel(f []string) {
	if len(f) < 2 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range strings.Split(f[1], "\n") {
		delete(s.towers, strings.TrimSpace(id)) // no-op on a nil map
	}
}

// SPEAKERS<TAB>rec<VT>rec…, each record being
// id<LF>freq|freq…<LF>owner<LF>[x,y,z]<LF>volume<LF>vehicle[<LF>ownerZ]
//
// The addon has two producers and they do not agree on the layout
// (fnc_sendSpeakerRadios.sqf, fnc_preparePositionCoordinates.sqf):
//
//   - A radio on the ground, in a ground container or in a vehicle sends six
//     fields, an empty owner and a real getPosASL.
//   - A radio carried by a player sends seven: the owner's name, an *empty*
//     position, and the owner's own getPosASL height as the last field. The
//     position is meant to be taken from the unit the plugin already tracks —
//     which is why a carried radio was inaudible while this parser read the
//     seventh field as a water level and dropped the record as submerged.
//
// Unlike the tower verbs this is full state, not a delta: TFAR clears its whole
// speaker map and reinserts on every command, so an empty payload means "no
// speakers" rather than "nothing to say".
//
// Deliberately does not call noteGameData, for the same reason as the tower
// handlers: lastGameData is what gameRunning means, and a speaker can register
// before the mission is live.
func (s *Session) handleSpeakers(f []string, now time.Time) {
	s.logRawOnce("SPEAKERS", f)
	if len(f) < 2 {
		return
	}
	next := map[string]speakerRadio{}
	for _, rec := range strings.Split(f[1], speakerRecordSep) {
		p := strings.Split(strings.TrimSpace(rec), speakerFieldSep)
		if len(p) < 6 || p[0] == "" {
			continue
		}
		// A radio turned fully down is off, and an unreadable volume gives us no
		// audible range to work with — drop the record rather than guessing, and
		// let the rest of the payload through.
		volume, ok := parseFinite(p[4])
		if !ok || volume <= 0 {
			continue
		}
		var freqs []string
		for _, fr := range strings.Split(p[1], "|") {
			if len(freqs) >= maxRadiosPerList {
				break
			}
			if fr = strings.TrimSpace(fr); fr != "" {
				freqs = append(freqs, fr)
			}
		}
		if len(freqs) == 0 {
			continue
		}
		// An empty position marks a carried radio, whose place in the world is
		// wherever its owner is standing. Anything else is a real getPosASL.
		owner := strings.TrimSpace(p[2])
		posTxt := strings.TrimSpace(p[3])
		hasPos := posTxt != "" && posTxt != "[]"
		var pos vec3
		if hasPos {
			pos = parseVec(posTxt)
		} else if owner == "" {
			continue // no position and nobody to take one from
		}
		// Speakers do not work underwater, and the addon does that filtering
		// itself: the ground pass is gated on getPosASL z > 0, the vehicle pass on
		// TF_UNDERWATER_RADIO_DEPTH, and a carried radio is only enumerated when
		// canUseSWRadio/canUseLRRadio say the depth allows it. So the seventh
		// field — the owner's height — is only a backstop for a submerged owner
		// whose radio the addon let through.
		if len(p) > 6 {
			if z, ok := parseFinite(p[6]); ok &&
				z < underwaterRadioDepth {
				continue
			}
		}
		// The vehicle matters for its isolation only; the intercom does not
		// consult it. One that cannot be read is none.
		vehicle, ok := parseVehicleDesc(p[5])
		if !ok {
			vehicle = vehicleDesc{id: noVehicle, slot: noIntercomSlot}
		}
		// Classify before the owner is folded into the key: the shape that says
		// which kind of radio this is belongs to the record's own id.
		kind := speakerKindOf(p[0])
		key := p[0]
		if owner != "" {
			key = owner + speakerKeySep + p[0]
		}
		// A radio that receives two channels at volumes of their own is two
		// records under one id (fnc_getSpeakerRadioData.sqf, TFAR since
		// November 2026); at one volume, and in every TFAR before, it is one
		// record with both frequencies.
		if had, ok := next[key]; ok && !slices.Equal(had.freqs, freqs) {
			key += speakerKeySep + strings.Join(freqs, "|")
		}
		if !roomFor(next, key) {
			continue
		}
		next[key] = speakerRadio{
			id: key, owner: owner, kind: kind, pos: pos, hasPos: hasPos,
			freqs: freqs, volume: volume, vehicle: vehicle,
		}
	}
	s.mu.Lock()
	s.speakers = next
	s.speakersSeen = now
	s.mu.Unlock()
}

// speakerAudibleRange is TFAR's speaker-mode distance curve: below 20 the
// volume scales the mission's TF_speakerDistance, above it the volume *is* the
// distance, at 1.9 m per step. cfg is TF_speakerDistance, defaulted when the
// FREQ tail has not told us otherwise.
func speakerAudibleRange(volume, cfg float64) float64 {
	if cfg <= 0 {
		cfg = defaultSpeakerDistance
	}
	if volume < 20 {
		return volume / 10 * cfg
	}
	return volume * 1.9
}

// SETCFG<TAB>key<TAB>value<TAB>type
func (s *Session) handleSetCfg(f []string) {
	if len(f) < 3 {
		return
	}
	if !knownConfig[f[1]] {
		return
	}
	value := f[2]
	if len(value) > maxConfigValue {
		value = strings.ToValidUTF8(value[:maxConfigValue], "")
	}
	s.mu.Lock()
	s.config[f[1]] = value
	s.mu.Unlock()
	// Log the keys we actually read, so a "why is this off?" can be answered from
	// the log rather than from a debugger. TFAR only sends SETCFG on a change, so
	// even headsetLowered is one line per toggle.
	switch f[1] {
	case "serious_channelName", "serious_channelPassword", "noAutomoveSpectator",
		"intercomEnabled", "intercomVolume", "intercomDucking", "headsetLowered",
		"objectInterceptionStrength", "muteSpectators", "spectatorCanHearFriendlies",
		"spectatorNotHearEnemies", "voiceCone", "tangentReleaseDelay":
		s.logf("SETCFG %s = %q", f[1], value)
	}
}

// autoMoveLocked reports whether we may currently be moved into, or held in,
// the radio channel. TFAR's plugin pulls the client into the serious channel for
// the whole mission and only noAutomoveSpectator stops it, and then only while
// the player counts as a spectator.
//
// **1.0 honours the setting. 0.9.12 never moves the dead.** The two dialects
// differ because only one of them can state an answer: 0.9.12 has no SETCFG, so
// the setting cannot arrive there at all, and no TFAR_forceSpectator on the wire
// either — every dead player would be dragged in without exception. Under the
// death model that branch has (see legacy.go) the radio channel is one where a
// dead player hears nobody but other dead players, and being pinned in it with
// no way out is the worst of both, so the gate stays unconditional there.
//
// On 1.0 the mission decides, defaulting to TFAR's own default (settings.hpp) of
// moving spectators when SETCFG has not said otherwise. What the gate then
// counts as a spectator is still stricter than upstream: TFAR's isSpectating is
// TFAR_forceSpectator alone, so a player who has merely been killed is a
// spectator to us but not to upstream. That deviation now only binds on a
// mission that asked for the gate in the first place.
//
// Only the *move* is gated, exactly as noAutomoveSpectator gates it: game mode,
// the rename and all the audio continue, and nobody is moved *out* on death
// either. The effect where the gate holds is that a player who dies is left
// wherever they are and may walk to a spectator channel without being pulled
// back within the second; on respawn the gate reopens and they are returned to
// the radio channel.
//
// Before we have a POS for ourselves there is nothing to gate on, so allow the
// move — that window is a tick or two at mission start, and refusing there would
// mean never joining at all.
//
// s.mu must be held.
func (s *Session) autoMoveLocked() bool {
	u := s.units[s.selfNick]
	if u == nil || s.selfAliveLocked(u) {
		return true
	}
	if s.dialect == dialectLegacy {
		return false
	}
	return !isTrue(s.config["noAutomoveSpectator"])
}

// dframe asks TFAR to resend config until we know the serious-mode channel.
func (s *Session) dframe() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config["serious_channelName"] == "" {
		return "NEEDCFG"
	}
	return "OK"
}

// isSpeaking reports talking/receiving per unit, matching TFAR's plugin: two
// chars (talking, receiving) per unit, tab-separated in bulk mode. Talking
// is the unit's own voice; receiving is that unit's transmission arriving
// over one of our radios, which is what the addon's radio-receive hints and
// ai_hearing act on.
func (s *Session) isSpeaking(units []string, bulk bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	digit := func(on bool) byte {
		if on {
			return '1'
		}
		return '0'
	}
	for _, u := range units {
		b.WriteByte(digit(s.speaking[u]))
		b.WriteByte(digit(s.receiving[u]))
		if bulk {
			b.WriteByte('\t')
		}
	}
	return b.String()
}

// tsInfo answers TS_INFO from live client state. Answered through the Answers
// hook rather than from anything cached here, and without s.mu held: the hook
// reads the client's own connection snapshot, which must stay free to take
// whatever locks it needs.
func (s *Session) tsInfo(f []string) string {
	if len(f) < 2 {
		return ""
	}
	s.mu.Lock()
	a := s.answers
	s.mu.Unlock()
	switch f[1] {
	case "PING":
		return "PONG" // the extension (plugin) is present
	case "VERSION":
		if a == nil {
			return ""
		}
		return a.Version()
	case "CHANNEL":
		if a == nil {
			return ""
		}
		return a.ChannelName()
	case "SERVER":
		// 0.9.12 shows this to the player (fn_getTeamSpeakServerName.sqf); 1.0
		// asks for it too, from its diagnostics.
		if a == nil {
			return ""
		}
		return a.ServerName()
	case "SERVERUID":
		if a == nil {
			return ""
		}
		return a.ServerUID()
	case "CHANNELID":
		if a == nil {
			return ""
		}
		return a.ChannelID()
	}
	return ""
}

func (s *Session) endMission() {
	s.mu.Lock()
	s.missionEnded = true
	s.mu.Unlock()
}

// expireUnitsLocked drops units TFAR has stopped reporting, so a player who left
// the mission cannot linger at their last position. s.mu must be held.
//
// 0.9.12 takes the other branch entirely: there, a unit going quiet means it
// died, and forgetting it is the one thing we must not do. See deadUnitsLocked.
func (s *Session) expireUnitsLocked(now time.Time) {
	if s.dialect == dialectLegacy {
		s.deadUnitsLocked()
		return
	}
	for name, u := range s.units {
		if name != s.selfNick && now.Sub(u.lastSeen) > unitExpiry {
			delete(s.units, name)
		}
	}
}

// noteGameData records that a mission-only command just arrived.
func (s *Session) noteGameData(now time.Time) {
	s.mu.Lock()
	s.lastGameData = now
	s.mu.Unlock()
}

// gameRunning reports whether a mission is currently feeding us position and
// frequency data. Before the first POS/FREQ it is false: the extension's very
// first call may well come from the lobby.
func (s *Session) gameRunning(now time.Time, within time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.lastGameData.IsZero() && now.Sub(s.lastGameData) <= within
}

// GameDataAge renders how long ago POS or FREQ last arrived, for the log and
// the debug view.
func (s *Session) GameDataAge(now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastGameData.IsZero() {
		return "never"
	}
	return now.Sub(s.lastGameData).Round(time.Millisecond).String()
}

// blockRejoin latches out re-entry to game mode until game data stops, or
// rejoinLatchMax elapses; see Session.rejoinBlockedUntil.
func (s *Session) blockRejoin(now time.Time) {
	s.mu.Lock()
	s.rejoinBlockedUntil = now.Add(rejoinLatchMax)
	s.mu.Unlock()
}

// allowRejoin lifts the latch once the mission's data has actually dried up.
func (s *Session) allowRejoin() {
	s.mu.Lock()
	s.rejoinBlockedUntil = time.Time{}
	s.mu.Unlock()
}

// rejoinBlocked reports whether the latch is still holding us out of game mode.
func (s *Session) rejoinBlocked(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Before(s.rejoinBlockedUntil)
}

// resetMission drops everything tied to the mission that just ended, so a later
// rejoin cannot briefly report ghost players at their last known positions or
// leave a radio stuck keyed.
func (s *Session) resetMission() {
	s.mu.Lock()
	s.units = map[string]*unit{}
	s.speaking = map[string]bool{}
	s.receiving = map[string]bool{}
	s.radios = nil
	// Towers are edge-triggered on the wire, so the next mission re-registers
	// them from its own InitPost handlers. Keeping them would leave the previous
	// mission's coverage in place over a map that no longer has those objects.
	s.towers = nil
	s.speakers = nil
	s.speakersSeen = time.Time{}
	s.speakerDist = 0
	// Back to TFAR's defaults rather than to zero: a coefficient of 0 is a
	// legitimate mission setting meaning "terrain does not attenuate", so it
	// cannot double as "not yet told". The next mission's first FREQ overwrites
	// these within ~2 s either way.
	s.terrainCoef = defaultTerrainCoef
	s.recvDistMult = defaultRecvDistMult
	// Same reasoning, and it matters more here: a player whose mission ended while
	// they were unconscious or wearing earplugs must not carry that deafness into
	// the next one for the ~2 s before its first FREQ arrives.
	s.hearingVolume = defaultHearingVolume
	s.tangents = nil
	// The next mission may put the player in different radios entirely, and a
	// stale classname → subtype entry would theme one of them wrongly until it
	// was first keyed.
	s.radioSubtypes = nil
	s.mu.Unlock()
}

// parseHeading reads the POS direction field, which TFAR may send either as a
// scalar compass heading (degrees) or as a "[x,y,z]" facing vector. A vector is
// converted to a compass bearing with atan2(x, y) — the same convention the
// client uses to display heading and that dirVec round-trips.
func parseHeading(s string) float64 {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") {
		v := parseVec(s)
		deg := math.Atan2(v[0], v[1]) * 180 / math.Pi
		if deg < 0 {
			deg += 360
		}
		return deg
	}
	deg, _ := parseFinite(s)
	return deg
}

// isTrue reads a TFAR boolean field. TFAR formats SQF booleans as "true"/"false";
// "1"/"0" are also accepted for robustness.
func isTrue(s string) bool {
	s = strings.TrimSpace(s)
	return s == "true" || s == "1"
}

// parseVec parses "[x,y,z]" into a vector.
func parseVec(s string) vec3 {
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "["), "]")
	parts := strings.Split(s, ",")
	var v vec3
	for i := 0; i < 3 && i < len(parts); i++ {
		v[i], _ = parseFinite(parts[i])
	}
	return v
}

// parseRadioFreqs pulls the <frequency><code> token from each entry of a
// TFAR radio array like ["150.000A|1|both|radio_0","152.0|..."]. Empty and
// the "No_SW_Radio"/"No_LR_Radio" placeholders are skipped.
func parseRadioFreqs(arr string) []string {
	radios := parseRadios(arr, "")
	if radios == nil {
		return nil
	}
	out := make([]string, len(radios))
	for i, r := range radios {
		out[i] = r.freq
	}
	return out
}

// parseRadios parses a TFAR radio array like ["150.000A|6|1|tf_anprc152",...]
// into structured radios of the given kind. Each token is
// "<frequency><code>|<volume>|<stereo>|<classname>", matching what
// TFAR_fnc_sendFrequencyInfo formats. Empty entries and the
// "No_SW_Radio"/"No_LR_Radio" placeholders are skipped.
func parseRadios(arr, kind string) []radioInfo {
	arr = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(arr), "["), "]")
	if arr == "" {
		return nil
	}
	var out []radioInfo
	// ordinals separates radios that share a class, counted per (kind, class)
	// within this message. See radioID.
	ordinals := map[string]int{}
	for _, entry := range strings.Split(arr, ",") {
		entry = strings.Trim(strings.TrimSpace(entry), "\"")
		if entry == "" || strings.HasPrefix(entry, "No_") {
			continue
		}
		parts := strings.Split(entry, "|")
		freq := parts[0]
		if freq == "" {
			continue
		}
		// A player carries a handful of radios. The list is the peer's, so
		// it is bounded like the tables are; what is past the bound is not
		// a radio anybody is holding.
		if len(out) >= maxRadiosPerList {
			break
		}
		r := radioInfo{freq: freq, kind: kind, stereo: "both", volume: 1}
		if len(parts) > 3 {
			r.class = strings.TrimSpace(parts[3])
		}
		// The ordinal counts every radio the player carries, not every radio the
		// payload keeps. Turn the first of two identical radios fully down and
		// the survivor would otherwise inherit its id, resetting the receive
		// filter's delay line and the squelch tracking on the far side of the
		// game API — from a volume knob, which changes nothing about which radio
		// it is. Silenced radios stay in this list (see radioInfo.off), so the
		// property now falls out of the loop rather than depending on where the
		// drop sits; keep it stated, because moving the drop back here would
		// break it silently.
		r.id = radioID(kind, r.class, ordinals)
		if len(parts) > 1 {
			r.volume = radioVolumeGain(parts[1])
			// A radio turned fully down is off. TFAR's curve bottoms out at
			// 0.0001 rather than zero, so without this a "silent" radio stays
			// ~-80 dB audible and still costs a DSP path; worse, the game API
			// reads a non-positive volume as "unset" and would restore it to
			// unity (gamevoice.radioVolume). It is flagged here and omitted from
			// the payload by buildState rather than dropped outright, so that a
			// tangent naming it can still be attributed to it — keying a
			// silenced radio still transmits, and it must do so as itself.
			r.off = r.volume <= 0
		}
		if len(parts) > 2 {
			r.stereo = stereoName(parts[2])
		}
		out = append(out, r)
	}
	return out
}

// radioID synthesizes a radio's identity on the game API as
// "<kind>:<class>#<ordinal>", where ordinal counts radios of that (kind, class)
// already seen in this FREQ message. ordinals is updated in place.
//
// TFAR gives us nothing better. The FREQ token's 4th field is a classname, which
// a player carrying two of the same radio repeats, so the class alone cannot
// separate them; the ordinal does. It is a synthesized id, and deliberately so —
// nothing downstream parses it, and the format can change without a wire break.
//
// What it must be is *stable*, because the client keys per-radio DSP state on it
// and an id that moved every tick would reset a receive filter's delay line 13
// times a second. Each part earns that:
//
//   - kind is which of the two FREQ arrays the entry came from — fixed by the
//     addon, not by anything the player does.
//   - class is the item classname, fixed for the life of the item.
//   - the ordinal counts within one (kind, class), so gaining or losing an
//     unrelated radio cannot shift it. It moves only when the player gains or
//     drops a radio of the same class and kind, which is a real inventory
//     change and the one case where resetting the effect is right.
//
// It deliberately does not include the frequency: retuning a radio must keep its
// identity, or every dial turn would restart its DSP state and fire a spurious
// squelch.
//
// The one assumption is that TFAR emits the array in a consistent order.
// TFAR_fnc_sendFrequencyInfo walks the player's radio list, so it does. If a
// capture ever shows otherwise, the fix is to sort parseRadios' output by
// (kind, class, freq) before assigning ordinals — not to sort unconditionally,
// which would make the ordinal jump whenever a *frequency* changed and give up
// the property above.
func radioID(kind, class string, ordinals map[string]int) string {
	if class == "" {
		// A short token carries no class (TestRadioDefaultsSurviveShortTokens).
		// A shared placeholder still separates such radios from each other by
		// ordinal, which is all the identity there is to have.
		class = "radio"
	}
	key := kind + ":" + class
	n := ordinals[key]
	ordinals[key] = n + 1
	return key + "#" + strconv.Itoa(n)
}

// stereoName maps TFAR's numeric stereo setting to the ear placement the game
// API uses. TFAR_fnc_getSwStereo returns 0 = both, 1 = left only, 2 = right
// only; passing those digits through verbatim is why every radio used to play
// in both ears. The spelled-out names are accepted too, so a hand-written or
// future payload still works.
func stereoName(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "left":
		return "left"
	case "2", "right":
		return "right"
	default:
		return "both"
	}
}

// radioVolumeGain converts TFAR's radio volume — an integer 0..10 from the
// radio's own UI — into the linear gain the game API expects, using the plugin's
// curve (helpers::volumeMultiplifier: ((v+1)/10)^4). An unparseable value falls
// back to unity so a malformed token never silently mutes a radio.
//
// The curve is deliberately not clamped to 1: at volume 10 it returns 1.4641,
// and TFAR uses that as an input trim into the radio effect (which then clamps
// to ±1), not as an output gain. The client applies it the same way — see
// audio.mixRadioPathLocked.
//
// Volume 0 is the exception: TFAR's curve bottoms out at 0.0001 rather than
// silence, so this returns a hard 0 as an explicit "off" sentinel and
// parseRadios drops the radio.
func radioVolumeGain(s string) float64 {
	v, ok := parseFinite(s)
	if !ok {
		return 1
	}
	if v <= 0 {
		return 0
	}
	return math.Pow((v+1)/10, 4)
}

// wavesField reads the sea state, clamped to 0..1; absent or unreadable is
// calm water, which is what TFAR assumes when the addon sends nothing.
func wavesField(f []string, i int) float64 {
	v, ok := floatField(f, i)
	if !ok || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
