// Package gamevoice holds the game-integration audio model: the JSON types
// exchanged over TBDSpeak's local game API and the pure
// reach/gain computation that turns in-game position and radio state into a
// per-speaker playback gain. It has no UI, audio, or network dependencies so
// it can be unit-tested in isolation.
package gamevoice

import "math"

// Vec3 is a game-world coordinate or direction, [x, y, z] in meters.
type Vec3 [3]float64

// Self describes the local player for one game-state update.
type Self struct {
	UnitID   string `json:"unitId"`
	Nickname string `json:"nickname"` // local in-game name (drives auto-rename)
	Pos      Vec3   `json:"pos"`
	Dir      Vec3   `json:"dir"`
	IsAlive  bool   `json:"isAlive"`
	// IsSpectator is the mission's spectator flag (TFAR_forceSpectator, POS
	// field 12). Deliberately distinct from IsAlive: the mission sets it, so it
	// lags a kill by seconds — or is never set at all in a mission with no
	// spectator system.
	//
	// Only the Spectator settings read it, as upstream does (plugin.cpp:506-517
	// gates them all on isSpectating). The general dead/alive audibility rules
	// keep using IsAlive, which is the fast signal. Conflating the two would make
	// HearFriendlies=false deafen a merely-dead player outright.
	IsSpectator bool `json:"isSpectator,omitempty"`
	// Unpositioned says the coordinates in this frame cannot be related to the
	// local player's, so anything that would be decided by a distance between
	// them is inaudible instead of being decided on a meaningless number.
	//
	// It exists for TFAR 0.9.12, which reports every unit relative to the local
	// player's eyes but stops subtracting that origin the moment the player dies
	// (fn_preparePositionCoordinates.sqf), leaving a dead spectator looking at
	// absolute world coordinates from [0,0,0] — everyone tens of kilometres
	// away. Silence is not a concession there, it is upstream's answer:
	// setMuteForDeadPlayers (plugin.cpp:1356) mutes every client the plugin has
	// data for while you are dead, and the audio callback leaves only the ones it
	// has *no* data for alone. The dead hear the dead and nobody else.
	//
	// So this never silences a spectator's own kind: directReach settles
	// dead-hears-dead before it is consulted. It only rules out the paths that
	// would have needed a distance.
	//
	// The bridge sets it only while the frame really is unusable, so it can be
	// taken at face value here.
	Unpositioned bool `json:"unpositioned,omitempty"`
	// RelativePositions says every position in this frame is measured from the
	// local player, who is therefore at the origin, rather than in world
	// coordinates. Nothing routes on it and nothing here reads it: the rules are
	// all distances and bearings between points in one frame, so they come out
	// the same either way. It exists so a debug view can say so — a position
	// column reading 0,0,0 for yourself is the single most alarming way for a
	// working integration to look broken.
	//
	// TFAR 0.9.12 is the case: it reports every unit relative to the local
	// player's eyes (fn_preparePositionCoordinates.sqf).
	RelativePositions bool `json:"relativePositions,omitempty"`
	// CanSpeak is false while the player physically cannot produce direct
	// speech — dead but not yet a spectator, or underwater without an isolated
	// vehicle. See Player.CanSpeak for why it is a pointer.
	CanSpeak *bool `json:"canSpeak,omitempty"`
	// VoiceVolume is the per-unit gain on this player's direct speech. See
	// Player.VoiceVolume; a pointer for the same reason.
	VoiceVolume *float64 `json:"voiceVolume,omitempty"`
	// SpeakDistance is the maximum direct-speech range in meters (TFAR's
	// speak-volume distance). Zero falls back to DefaultSpeakDistance.
	SpeakDistance float64 `json:"speakDistance"`
	// FullDuplex false means the set the player is keying does not receive
	// while they key it: a transmission arriving on that net is heard on
	// their other radios only, as a real hand-held works and as TFAR does
	// unless the mission turns full_duplex on. The match is on the radio's
	// model (Radio.Class, else its ID), reproducing upstream's quirk that a
	// player carrying two identical sets mutes both while keying either.
	//
	// A pointer so that an integration which does not model the setting
	// changes nothing: nil keeps every radio receiving, which is what every
	// integration got before the field existed. The TFAR bridge always sets
	// it, from the mission's full_duplex, whose default is off.
	FullDuplex *bool `json:"fullDuplex,omitempty"`
	// CanUseShortWave, CanUseLongRange and CanUseDiver are whether the local
	// player can use a set of that kind right now: TFAR's canUseSWRadio and
	// siblings, false under water unless inside an isolated vehicle (the
	// diver set the other way round). A listener who cannot use a kind does
	// not receive on it (clientData.cpp:239, :251). Pointers so that an
	// integration which does not model them changes nothing: nil is usable.
	CanUseShortWave *bool `json:"canUseShortWave,omitempty"`
	CanUseLongRange *bool `json:"canUseLongRange,omitempty"`
	CanUseDiver     *bool `json:"canUseDiver,omitempty"`
	// Frequencies the local player currently monitors (radio receive).
	MonitoredFrequencies []string `json:"monitoredFrequencies"`
	// Vehicle is the vehicle the player occupies, absent when on foot. It decides
	// intercom membership; see intercom.go.
	Vehicle *Vehicle `json:"vehicle,omitempty"`
	// HearingVolume is how well the local player can hear — TFAR's tf_globalVolume,
	// which ACE writes from earplugs, hearing protection, unconsciousness and blast
	// deafness (ace_common_fnc_setHearingCapability). 1 is unaffected, 0 is stone
	// deaf, and nothing caps the top end because upstream does not either.
	//
	// A pointer because 0 is a real value: an absent field must read as full
	// hearing, not as silence. Use HearingGain rather than the field.
	//
	// Like Player.OcclusionCutoffHz this is a *rendering* parameter, not a reach
	// one, so Hear ignores it and the caller hands it to the audio engine. That
	// division is load-bearing rather than tidiness: upstream applies the gain to
	// the speaker's already-mixed buffer (plugin.cpp:731), downstream of both the
	// audibility gate and the radio error levels, so being hard of hearing changes
	// how loud people are without changing who is in range or how garbled they
	// sound. Folding it into Hear would move both.
	HearingVolume *float64 `json:"hearingVolume,omitempty"`
}

// HearingGain resolves HearingVolume, defaulting an absent or nonsensical value
// to full hearing. Follows canSpeak and hearFriendlies in applying the true
// default at the point of use; exported because the client reads it to drive the
// audio engine.
func (s Self) HearingGain() float64 {
	if s.HearingVolume == nil || *s.HearingVolume < 0 {
		return 1
	}
	return *s.HearingVolume
}

// Player describes one remote player for a game-state update. The TFAR
// bridge has no TBDSpeak UIDs, so it identifies players by Nickname; a
// native integration may use UID instead.
type Player struct {
	UnitID   string `json:"unitId"`
	UID      string `json:"uid,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Pos      Vec3   `json:"pos"`
	Dir      Vec3   `json:"dir"`
	IsAlive  bool   `json:"isAlive"`
	// IsSpectator is this player's mission spectator flag. See Self.IsSpectator
	// for why it is not the same thing as !IsAlive.
	IsSpectator bool `json:"isSpectator,omitempty"`
	// IsEnemy reports whether this player is on a side hostile to the listener.
	// It is meaningful only while the *listener* spectates, and only the
	// Spectator settings read it: the addon computes it solely for a spectating
	// local player and reports false otherwise
	// (fnc_preparePositionCoordinates.sqf:92-95), which is safe precisely
	// because nothing else consults it.
	IsEnemy bool `json:"isEnemy,omitempty"`
	// CanSpeak is false while this player cannot produce direct speech at all:
	// killed but not yet flagged a spectator by the mission, or underwater.
	// It is the fastest death signal the game integration has — the Arma bridge
	// derives it from TFAR's per-frame POS data and its instant KILLED event,
	// where the spectator flag can lag a kill by seconds.
	//
	// A pointer so that omitting it means "can speak": an integration that does
	// not model this must not silence every player it reports.
	CanSpeak *bool `json:"canSpeak,omitempty"`
	// VoiceVolume is a linear gain on this player's direct speech — TFAR's
	// tf_voiceVolume, which upstream documents as a public API variable. 1 is an
	// unmodified voice and 0 is silence, which is how a mod or a mission script
	// mutes someone's speech without killing them.
	//
	// A pointer because 0 is a real value, the same reason HearingVolume is one:
	// an absent field must read as unity, not as silence. Use SpeakGain.
	//
	// Direct speech only, as upstream: it does not touch this player's radio,
	// intercom or loudspeaker paths.
	VoiceVolume *float64 `json:"voiceVolume,omitempty"`
	// TxFrequencies are the radio frequencies this player is transmitting on
	// right now (empty when not keyed). Populated from the server's radio
	// state relay, not from the local extension.
	TxFrequencies []string `json:"txFrequencies,omitempty"`
	// TxKinds maps each of those frequencies to the kind of radio sending on it
	// (sw | lr | dd), also from the relay. It exists to identify the one radio
	// that cannot hear its own transmission — see speakerPaths. A missing entry
	// means unknown, and excludes nothing.
	TxKinds map[string]string `json:"-"`
	// TxModels maps each transmitting frequency to the *classname* of the radio
	// sending on it, from the same relay. It exists so a listener can play the
	// sender's squelch rather than their own, which is what TFAR does
	// (plugin.cpp:1005). Advisory and often empty — a missing entry falls back
	// to the listener's own radio kind and nothing else changes.
	TxModels map[string]string `json:"-"`
	// SpeakDistance is this speaker's direct-speech range in meters (their own
	// whisper/normal/yelling mode), relayed from their client via the server.
	// Zero falls back to DefaultSpeakDistance. Not provided by the local
	// extension — a listener's game data never carries a remote's voice mode.
	SpeakDistance float64 `json:"-"`
	// Vehicle is the vehicle this player occupies. Unlike SpeakDistance it does
	// arrive in the local game data: every client's own position feed reports the
	// vehicle descriptor of every unit it can see, so this is local knowledge
	// rather than something only the speaker's client has.
	Vehicle *Vehicle `json:"vehicle,omitempty"`

	// TerrainInterception is how much terrain stands between the listener and
	// this player: 0 for a clear line of sight, otherwise the height in metres at
	// which the midpoint of the path clears the ground from both ends. It
	// lengthens the effective *radio* distance — see effectiveRadioDistance.
	//
	// Local knowledge, like Vehicle: the integration measures it from the
	// listener's own position, so a listener never needs the sender's copy.
	TerrainInterception float64 `json:"terrainInterception,omitempty"`
	// ObjectInterception is how many voice-blocking objects stand between the
	// listener and this player. Each one adds 2 m to the *direct-speech* distance
	// (TFAR: plugin.cpp:541), which is the only level effect obstacles have.
	//
	// TerrainInterception and ObjectInterception are mutually exclusive in
	// practice: TFAR measures terrain only for distant players and obstacles only
	// for near ones, and reports 0 for whichever does not apply.
	ObjectInterception int `json:"objectInterception,omitempty"`
	// OcclusionCutoffHz is the low-pass corner the direct path should be filtered
	// through, already resolved from the obstacle count and TFAR's
	// objectInterceptionStrength; 0 means no filter. It is a rendering parameter
	// rather than a reach one, so Hear ignores it and the caller hands it to the
	// audio engine.
	OcclusionCutoffHz float64 `json:"occlusionCutoffHz,omitempty"`
}

// Propagation is the mission-wide half of TFAR's radio propagation model: the
// constants that turn a player's TerrainInterception into extra metres. The zero
// value means TFAR's defaults, so an integration that does not model terrain can
// leave it out entirely.
type Propagation struct {
	// TerrainCoefficient is TFAR's terrainIntersectionCoefficient, the multiplier
	// on the interception height. Zero means "not supplied" and resolves to the
	// default; a mission that genuinely wants terrain disabled sets the
	// interception itself to nothing by not measuring it.
	TerrainCoefficient float64 `json:"terrainCoefficient,omitempty"`
	// ReceivingDistanceMult scales the whole effective distance, so a mission can
	// shorten every radio at once. Zero resolves to 1.
	ReceivingDistanceMult float64 `json:"receivingDistanceMult,omitempty"`
	// SpeakRangeScale multiplies every direct-speech range — TFAR's whisper 5 /
	// normal 20 / yell 60 — before the falloff curve and the audibility gate, so
	// the three modes shorten or lengthen together and keep their proportions.
	// Zero resolves to 1, i.e. TFAR's own ranges.
	//
	// Unlike the two fields above this one is *not* a TFAR concept: it is server
	// policy, pushed to every client in the Welcome so an event can settle on one
	// set of ranges that no individual client can widen for itself.
	SpeakRangeScale float64 `json:"speakRangeScale,omitempty"`
	// DirectLevelTrim is a flat gain on the in-world direct path, for reconciling
	// our rendering level with TFAR's. Zero resolves to 1.
	//
	// It exists because upstream's level is set by X3DAudio's mono-to-stereo
	// matrix, which distributes one source across both output channels, where our
	// balance law holds the near ear at unity (spatial.go, panFarFloor). The size
	// of that offset is not derivable from upstream's source — X3DAudio does the
	// distribution internally — so it has to be measured and dialled in rather
	// than hardcoded. Server policy for the same reason as SpeakRangeScale.
	//
	// Spectator-to-spectator comms are deliberately exempt; see directGain.
	DirectLevelTrim float64 `json:"directLevelTrim,omitempty"`
	// WavesLevel is the sea state, 0 calm to 1 storm (TFAR's wavesLevel). It
	// sets how far a radio reaches through water: distanceForDiverRadio is
	// 70 + 230·(1 − waves) metres, and every underwater metre of a radio hop
	// costs range/that much of the set's range (clientData.cpp:203-204).
	WavesLevel float64 `json:"wavesLevel,omitempty"`
}

// distanceForDiverRadio is how far a radio reaches through water at the
// given sea state (helpers.cpp:352-353).
func distanceForDiverRadio(waves float64) float64 {
	waves = math.Max(0, math.Min(1, waves))
	return 70 + 230*(1-waves)
}

// underwaterLength is how much of the straight line between a and b lies
// below sea level, which is z = 0 in Arma's absolute coordinates.
func underwaterLength(a, b Vec3) float64 {
	d := distance(a, b)
	switch {
	case a[2] >= 0 && b[2] >= 0:
		return 0
	case a[2] < 0 && b[2] < 0:
		return d
	}
	// One end above, one below: the fraction of the segment under water is
	// the fraction of the height difference below zero.
	lo, hi := a[2], b[2]
	if lo > hi {
		lo, hi = hi, lo
	}
	return d * (-lo / (hi - lo))
}

func (s Self) canUseShortWave() bool { return s.CanUseShortWave == nil || *s.CanUseShortWave }
func (s Self) canUseLongRange() bool { return s.CanUseLongRange == nil || *s.CanUseLongRange }
func (s Self) canUseDiver() bool     { return s.CanUseDiver == nil || *s.CanUseDiver }

// A living player who cannot speak and is below sea level is a diver: TFAR
// renders them at 5 m through a 100 Hz low-pass with a ×14 make-up gain
// (CANT_SPEAK_*, plugin.cpp), which is bubbles rather than silence. The
// dead stay muted outright: that path has to be instant.
const (
	cantSpeakDistance  = 5.0
	cantSpeakLowPassHz = 100.0
	cantSpeakGain      = 14.0
)

// Spectator is the listener's spectator audibility settings — TFAR's
// muteSpectators, spectatorCanHearFriendlies and spectatorNotHearEnemies
// (settings.hpp:20-31). They bind only while the listener is a spectator, and
// each one can only ever take a speaker away; the zero value hears everyone,
// which is what TFAR ships.
type Spectator struct {
	// MuteOthers is TFAR's muteSpectators: while spectating, hear nothing from
	// other spectators. Default false, so a plain bool is enough.
	//
	// TBDSpeak also gates the listener's own microphone on it — see
	// State.SelfMuted, which is a deliberate deviation from upstream.
	MuteOthers bool `json:"muteOthers,omitempty"`
	// HearFriendlies is TFAR's spectatorCanHearFriendlies: while spectating,
	// hear living players on a friendly side.
	//
	// A pointer because it defaults to *true*, the same reason Player.CanSpeak
	// and Intercom.Enabled are: an integration that omits the field must not
	// silence anyone.
	HearFriendlies *bool `json:"hearFriendlies,omitempty"`
	// HearEnemies is the positive sense of TFAR's spectatorNotHearEnemies (which
	// defaults false, i.e. enemies are audible). The wire key is inverted on the
	// bridge side, where the TFAR name is; nothing past that boundary has to
	// remember the double negative. Pointer for the same reason as
	// HearFriendlies.
	HearEnemies *bool `json:"hearEnemies,omitempty"`
}

// hearFriendlies and hearEnemies apply the true defaults, following
// Player.canSpeak.
func (sp Spectator) hearFriendlies() bool { return sp.HearFriendlies == nil || *sp.HearFriendlies }
func (sp Spectator) hearEnemies() bool    { return sp.HearEnemies == nil || *sp.HearEnemies }

// spectatorMutes reports whether the listener's spectator settings silence this
// speaker outright, porting plugin.cpp:506-517.
//
// Upstream splits this across two tests that reach the same place. muteSpectators
// nulls the buffer directly (:506). The friendly/enemy pair build
// isNotHearableInNonPureSpectator (:512), which — with the speaker not being a
// spectator, so isHearableInPureSpectator is false — makes isHearableInSpectator
// false and nulls the buffer at :517. Both are a full mute rather than an
// attenuation, so they collapse into one predicate here.
func spectatorMutes(self Self, p Player, sp Spectator) bool {
	// The rules bind on isSpectating alone. A living listener is unaffected, and
	// so is one who is merely dead — see Self.IsSpectator.
	if !self.IsSpectator {
		return false
	}
	if p.IsSpectator {
		return sp.MuteOthers
	}
	if p.IsEnemy {
		return !sp.hearEnemies()
	}
	return !sp.hearFriendlies()
}

// TFAR's propagation defaults (server_radio_data.hpp:74, task_force_radio.hpp:79).
const (
	defaultTerrainCoefficient    = 7.0
	defaultReceivingDistanceMult = 1.0
	// The two server-policy fields default to "no adjustment", so an operator who
	// never writes a [voice] section gets TFAR's behaviour unchanged.
	defaultSpeakRangeScale = 1.0
	defaultDirectLevelTrim = 1.0
)

// resolve applies TFAR's defaults, so the zero Propagation means "as TFAR ships".
func (pr Propagation) resolve() Propagation {
	if pr.TerrainCoefficient <= 0 {
		pr.TerrainCoefficient = defaultTerrainCoefficient
	}
	if pr.ReceivingDistanceMult <= 0 {
		pr.ReceivingDistanceMult = defaultReceivingDistanceMult
	}
	if pr.SpeakRangeScale <= 0 {
		pr.SpeakRangeScale = defaultSpeakRangeScale
	}
	if pr.DirectLevelTrim <= 0 {
		pr.DirectLevelTrim = defaultDirectLevelTrim
	}
	return pr
}

// effectiveRadioDistance lengthens a raw distance by the terrain standing in the
// way, porting clientData::effectiveDistanceTo (ts/src/clientData.cpp:125):
//
//	eff = d + tI·coef + tI·coef·(d/2000)
//	eff *= receivingDistanceMultiplicator
//
// The first term is a flat penalty for having to get over the obstacle at all;
// the second scales it with range, so the same hill costs proportionally more on
// a long link than a short one. Upstream's own worked example is in the comment
// above that line.
//
// This is the radio path only. Direct speech uses obstacles instead, and the two
// never both apply — see Player.ObjectInterception.
func effectiveRadioDistance(d, terrainInterception float64, pr Propagation) float64 {
	pr = pr.resolve()
	penalty := terrainInterception * pr.TerrainCoefficient
	return (d + penalty + penalty*(d/2000)) * pr.ReceivingDistanceMult
}

// Radio is one of the local player's radios, as reported by the extension.
type Radio struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"` // sw | lr | dd
	Frequency string  `json:"frequency"`
	Volume    float64 `json:"volume"`
	Stereo    string  `json:"stereo"`
	PTT       bool    `json:"ptt"`
	// Range is this radio's transmit range in meters. Zero falls back to a
	// per-kind default (see defaultRange). Used to relay the transmitting
	// radio's range so listeners can apply the distance cutoff and falloff.
	Range float64 `json:"range,omitempty"`
	// Class and Subtype name the radio *model*: the integration's classname
	// ("tf_anprc152") and its effect family ("digital" / "digital_lr" /
	// "airborne" / "phone"). Both are advisory and both may be empty — nothing
	// in this package reads them. They exist so the client can give a radio
	// model its own squelch, falling back to Kind when they are absent.
	//
	// Distinct from ID, which is opaque and identifies an *instance*: two
	// identical radios share a Class and must not share an ID.
	Class   string `json:"class,omitempty"`
	Subtype string `json:"subtype,omitempty"`
}

// Antenna is one mission-placed radio tower. A tower within reach of both ends
// of a transmission relays it: it carries a signal that could not make the
// distance directly, and supplies a loss of its own that can be lower than the
// distance would give. Mirrors TFAR's antennaManager.h.
type Antenna struct {
	ID  string `json:"id,omitempty"`
	Pos Vec3   `json:"pos"`
	// Range is the tower's own reach in meters, supplied per tower by the
	// mission. There is no default: a tower without one is inert.
	Range float64 `json:"range"`
}

// SpeakerRadio is a radio switched to speaker mode: it plays its traffic out
// loud from where the radio object stands, so anyone within Range hears it —
// with no radio of their own, which is the whole point of speaker mode.
//
// "Speaker" elsewhere in this package means the person talking; this is the
// physical object. See SpeakerRadioPath for the reception side.
type SpeakerRadio struct {
	ID string `json:"id"`
	// Owner is the player carrying the radio, matched against Player.Nickname,
	// and empty for a radio on the ground or in a vehicle. Kind is which of that
	// player's radios it is (sw | lr | dd).
	//
	// The pair is what makes a set stay silent for the transmission it is itself
	// sending without silencing its owner's *other* radios, which do receive it —
	// see speakerPaths.
	Owner string `json:"owner,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Pos   Vec3   `json:"pos"`
	// Frequencies this radio is tuned to. Traffic on any of them comes out.
	Frequencies []string `json:"frequencies"`
	// Range is the audible radius in meters, already resolved from whatever
	// volume model the integration uses.
	Range float64 `json:"range"`
	// Vehicle is what the radio stands in, if anything. Its isolation and the
	// listener's are between them unless they are in the same one.
	Vehicle *Vehicle `json:"vehicle,omitempty"`
}

// State is the body of POST /v1/game/state.
type State struct {
	Self    Self     `json:"self"`
	Players []Player `json:"players"`
	Radios  []Radio  `json:"radios"`
	// Antennas is the mission's full radio-tower list, restated on every update
	// rather than sent as a delta. Optional: an integration with no towers, or
	// no notion of them, simply omits it.
	Antennas []Antenna `json:"antennas,omitempty"`
	// SpeakerRadios is likewise the full set of radios currently in speaker
	// mode, restated every update.
	SpeakerRadios []SpeakerRadio `json:"speakerRadios,omitempty"`
	// AutoMove reports whether the integration wants the client kept in the game
	// channel right now. A pointer so an integration that omits it keeps the
	// existing behaviour; the Arma bridge derives it from TFAR's
	// noAutomoveSpectator setting and the player's spectator state.
	AutoMove *bool `json:"autoMove,omitempty"`
	// Intercom is the local player's intercom configuration, restated every
	// update. Omitted means TFAR's defaults — which matter only to an integration
	// that also reports vehicles, since nothing else can match.
	Intercom *Intercom `json:"intercom,omitempty"`
	// Propagation carries the mission's terrain coefficients, restated every
	// update. Omitted means TFAR's defaults, which is also what an integration
	// that never reports Player.TerrainInterception should send: with no terrain
	// measured, the coefficients multiply zero and change nothing.
	Propagation *Propagation `json:"propagation,omitempty"`
	// Spectator carries the listener's spectator audibility settings, restated
	// every update. Omitted means TFAR's defaults, which hear everyone — so an
	// integration with no notion of spectating can leave it out entirely.
	Spectator *Spectator `json:"spectator,omitempty"`
}

// IntercomOrDefault is the intercom configuration to use for this update,
// substituting TFAR's defaults when the integration omits it.
func (s State) IntercomOrDefault() Intercom {
	if s.Intercom == nil {
		return Intercom{}.resolve()
	}
	return s.Intercom.resolve()
}

// PropagationOrDefault is the propagation configuration to use for this update,
// substituting TFAR's defaults when the integration omits it.
func (s State) PropagationOrDefault() Propagation {
	if s.Propagation == nil {
		return Propagation{}.resolve()
	}
	return s.Propagation.resolve()
}

// SpectatorOrDefault is the spectator configuration to use for this update,
// substituting TFAR's defaults when the integration omits it.
func (s State) SpectatorOrDefault() Spectator {
	if s.Spectator == nil {
		return Spectator{}
	}
	return *s.Spectator
}

// SelfMuted reports whether the local player's own microphone should be gated.
//
// This is a deliberate deviation from TFAR. Upstream applies muteSpectators in
// onEditPlaybackVoiceDataEvent (plugin.cpp:506) and nowhere else, so it is
// receive-side only: a spectator who ticks the box stops hearing other
// spectators but keeps transmitting, and every spectator *without* the box
// ticked still hears them. Since it is a client-local CBA setting
// (fnc_initCBASettings.sqf:188-195, scope 0), mixed settings across a lobby are
// the normal case — so the asymmetry is not a corner case, it is the default
// outcome. Gating the microphone as well makes the setting mean what its name
// promises: you are out of the spectator room in both directions.
func (s State) SelfMuted() bool {
	return s.Self.IsSpectator && s.SpectatorOrDefault().MuteOthers
}

// DefaultSpeakDistance is the direct-speech range when Self.SpeakDistance is
// unset (meters) — TFAR's "normal" speaking volume is around here.
const DefaultSpeakDistance = 20.0

// canSpeak reports whether this player can produce direct speech, defaulting to
// true when the integration does not report the field.
func (p Player) canSpeak() bool { return p.CanSpeak == nil || *p.CanSpeak }

// CanSpeakOrDefault is Self's equivalent of Player.canSpeak.
func (s Self) CanSpeakOrDefault() bool { return s.CanSpeak == nil || *s.CanSpeak }

// AutoMoveOrDefault reports whether the client should keep the player in the
// game channel, defaulting to true when the integration does not say.
func (s State) AutoMoveOrDefault() bool { return s.AutoMove == nil || *s.AutoMove }

// directGain is the direct-speech gain and the low-pass corner the direct path
// should be rendered through (0 for none). The two are returned together because
// upstream picks the filter and the level in the same branch — see directReach.
func directGain(self Self, p Player, pr Propagation) (gain, lowPassHz float64) {
	// A speaker who cannot speak is silent, whatever the distance. This is what
	// cuts a player the instant they are killed: the game integration reports it
	// per frame, while the spectator flag below can trail the kill by seconds.
	// TFAR instead renders these at a 5 m range through a muffling filter
	// (CANT_SPEAK_DISTANCE); we mute outright, so the dead go quiet at once.
	if !p.canSpeak() {
		// Under water, or just killed: TFAR's canSpeak drops for both, and the
		// game integration reports it per frame, long before the mission
		// flags a corpse a spectator. The water is what tells them apart,
		// which only absolute positions can say: a living player below sea
		// level is a diver and gets the muffled path; everybody else is muted
		// outright, which is what stops a corpse being heard at once.
		if !p.IsAlive || p.IsSpectator || !self.IsAlive || self.Unpositioned ||
			self.RelativePositions || p.Pos[2] >= 0 {
			return 0, 0
		}
		pr = pr.resolve()
		reach := volumeAttenuation(distance(self.Pos, p.Pos), cantSpeakDistance)
		if reach <= 0 {
			return 0, 0
		}
		return reach * cantSpeakGain * pr.DirectLevelTrim * speakGain(p.VoiceVolume), cantSpeakLowPassHz
	}
	pr = pr.resolve()
	reach, hz := directReach(self, p, pr)
	// DirectLevelTrim corrects the *in-world* path's level against upstream's
	// X3DAudio rendering. Two spectators never take that path: upstream reaches
	// them through isHearableInPureSpectator, which bypasses the direct-speech
	// block entirely (plugin.cpp:514, :592), so there is no offset there to
	// correct and trimming them would just make the spectator room quiet.
	if self.IsAlive || p.IsAlive {
		reach *= pr.DirectLevelTrim
	}
	return reach * speakGain(p.VoiceVolume), hz
}

// directReach is the distance component of the direct-speech gain, plus the
// low-pass corner that goes with it.
//
// The filter is an either/or, and that is upstream's structure, not a
// simplification: plugin.cpp:558-571 is a single
// `if (vehicleVolumeLoss < 0.01 || isInSameVehicle) { …occlusion… } else
// { …vehicle isolation… }`. A player sealed inside a tank is never *also*
// occluded by the objects between you — the isolation filter replaces that
// stage outright. TestIsolationAndOcclusionAreMutuallyExclusive pins both
// directions, because letting one leak into the other would be silent.
func directReach(self Self, p Player, pr Propagation) (float64, float64) {
	switch {
	case !self.IsAlive && !p.IsAlive:
		// Both spectators: they hear each other at full volume, regardless of
		// distance (they share the spectator comms channel). Isolation cannot
		// apply here — the addon reports "no" vehicle for every spectator
		// (fnc_preparePositionCoordinates.sqf:31) — and upstream reaches this
		// case through isHearableInPureSpectator, which bypasses the direct-speech
		// block and its vehicle branch entirely.
		return 1, 0
	case self.IsAlive && !p.IsAlive:
		// The living never hear spectators.
		return 0, 0
	case self.Unpositioned:
		// No usable geometry, so the distance branch below cannot be reached on
		// anything but a guess — and upstream's answer for this listener is
		// silence anyway (see Self.Unpositioned). Only a spectator listening to a
		// living player lands here.
		//
		// Below the two cases above deliberately: neither is a distance rule, so
		// neither is something a broken frame should overturn. In particular the
		// first one is what still lets two spectators hear each other, which is
		// the whole of what a dead player is left with.
		return 0, 0
	}
	// Remaining cases — both alive, or a spectator listening to a living
	// player — attenuate by distance.
	//
	// How far a player is heard depends on *their* voice mode (the speaker's
	// whisper/normal/yell), not the listener's. p.SpeakDistance is the speaker's
	// TFAR speak range in meters (5/20/60), relayed from their own client; the
	// listener's local game data never carries it.
	maxDist := p.SpeakDistance
	if !(maxDist > 0) { // NaN-safe: relayed from the speaker's client
		maxDist = DefaultSpeakDistance
	}
	// Server policy scales the range before anything reads it, so the falloff
	// curve and the audibility gate move together and the three voice modes keep
	// their proportions to each other.
	maxDist *= pr.SpeakRangeScale
	// TFAR charges 2 m of extra distance for every voice-blocking object between
	// the two of you, before any falloff (plugin.cpp:541, "2m more dist for each
	// obstacle"). It is deliberately not clamped the way the filter's count is:
	// upstream clamps only the filter, so a deep stack of walls keeps costing
	// range after it has stopped getting any duller.
	//
	// This is the whole of the level effect. The occlusion low-pass itself runs
	// at unity gain and only changes timbre — see Player.OcclusionCutoffHz.
	d := distance(self.Pos, p.Pos) + objectInterceptionMetres*float64(p.ObjectInterception)
	// TFAR's hard audibility gate, on the same obstacle-inflated distance it uses
	// (plugin.cpp:546).
	//
	// Keep it even though curveGain's own tail now cuts first for every stock
	// voice mode: the gate is real upstream code, it is the thing that reads the
	// *unscaled* range, and it still binds if SpeakRangeScale is turned up past
	// the point where 1.25x exceeds range+15. Upstream evaluates
	// `distanceFromClient <= clientData->voiceVolume + 15` before and outside the
	// vehicle branch below, so isolation shrinks the falloff without moving the
	// cutoff. TestIsolationDoesNotMoveTheAudibilityGate pins it.
	if d > maxDist+audibleMargin {
		return 0, 0
	}
	loss := vehicleIsolationLoss(self.Vehicle, p.Vehicle)
	if loss < isolationBypass || sameVehicle(self.Vehicle, p.Vehicle) {
		return curveGain(d, maxDist), p.OcclusionCutoffHz
	}
	// The isolated branch. Both halves matter and it is easy to port only the
	// second: upstream's gain is
	//   volumeAttenuation(d, true, voiceVolume, 1-loss) * pow(1-loss, 1.2)
	// and that fourth argument multiplies maxDistance *inside* volumeAttenuation
	// (helpers.hpp:122-124). So isolation shortens the range as well as lowering
	// the level — without it a buttoned-up tank crew stay audible far too far,
	// at a plausible-sounding volume. TestIsolationShrinksSpeakRange pins it.
	//
	// The curveGain factor is *also* upstream, and is not a double-application
	// bug on our side: plugin.cpp:569 applies this scalar and then :583 runs
	// applyILD over the same buffer regardless of which branch produced it. So an
	// isolated speaker really is attenuated twice. Note the curve reads the
	// unscaled maxDist — CurveDistanceScaler is set from voiceVolume
	// (helpers.cpp:109), which the vehicle branch never touches.
	return curveGain(d, maxDist) *
			volumeAttenuation(d, maxDist*(1-loss)) * math.Pow(1-loss, isolationGainExponent),
		isolationCutoffHz(loss)
}

// Vehicle isolation, ported from TFAR's direct-speech block (plugin.cpp:558-571,
// clientData.hpp:187-196).
//
// The isolation amount is a property of the vehicle *class*, from
// addons/core/CfgVehicles.hpp: Tank 1.0, MRAP 0.7, Heli_Attack 0.7,
// Heli_Transport_01 0.3, Truck 0.4, Car/Air/SDV 0.1, Parachute 0.
//
// Worth knowing before anyone reports it as a bug: at the top of that range the
// model does not muffle, it silences. A Tank's 1.0 clamps the loss to 0.99,
// which scales the speak range to 20 * 0.01 = 0.2 m, and volumeAttenuation
// floors at twice its range — so a buttoned-up crew are inaudible from more than
// about 0.4 m outside the hull, filter corner notwithstanding. Only the lighter
// classes land in the audible-but-duller regime. Both are pinned:
// TestFullIsolationSilences and TestPartialIsolationMufflesWithoutSilencing.
const (
	// isolationBypass is upstream's `vehicleVolumeLoss < 0.01` test. Below it the
	// vehicle is treated as not isolating at all and the occlusion filter stands.
	isolationBypass = 0.01
	// isolationMaxLoss is upstream's clamp. It stops short of 1 so the filter
	// corner and the gain never reach zero outright.
	isolationMaxLoss = 0.99
	// isolationGainExponent is the 1.2 in `pow(1 - loss, 1.2)`.
	isolationGainExponent = 1.2
	// isolationCutoffBaseHz is the 20000 in `20000 * (1 - loss) / 4`, the corner
	// of the LowPass<2> upstream builds per distinct loss value.
	isolationCutoffBaseHz = 20000.0
)

// isolationCutoffHz is the vehicle filter's corner frequency for a given loss
// (clientData.hpp:194). At the 0.99 clamp it is 50 Hz, which is below the voiced
// range — the same floor the occlusion filter lands on, reached here by
// upstream's own arithmetic rather than by a clamp of ours.
func isolationCutoffHz(loss float64) float64 {
	return isolationCutoffBaseHz * (1 - loss) / 4
}

// vehicleIsolationLoss is `clamp(myIsolation + theirIsolation, 0, 0.99)`.
//
// It is deliberately asymmetric-looking but is not: sitting in a tank while the
// speaker stands outside costs your isolation alone, which is the whole point —
// the hull is between you either way.
func vehicleIsolationLoss(mine, theirs *Vehicle) float64 {
	loss := isolationOf(mine) + isolationOf(theirs)
	return min(max(loss, 0), isolationMaxLoss)
}

// isolationOf is one descriptor's contribution. A turned-out unit has its head
// out of the hatch and is not isolated at all: TFAR sends the literal "turnout"
// in place of the amount (fnc_vehicleId.sqf:49), which the bridge already
// decodes to isolation 0 — tested here as well so the intent survives a change
// on that side.
func isolationOf(v *Vehicle) float64 {
	if !v.present() || v.TurnedOut {
		return 0
	}
	return v.Isolation
}

// sameVehicle reports the bypass upstream spells
// `myVehicleDescriptor.vehicleName == hisVehicleDesriptor.vehicleName &&
// != "no"`: two people inside the same hull hear each other unfiltered, however
// isolating that hull is from the outside world.
func sameVehicle(mine, theirs *Vehicle) bool {
	return mine.present() && theirs.present() && mine.ID == theirs.ID
}

// objectInterceptionMetres is how much effective distance TFAR adds per
// voice-blocking object on the direct path (plugin.cpp:541).
const objectInterceptionMetres = 2.0

// audibleMargin is the slack TFAR allows past a speaker's own speak range before
// cutting them dead: `distanceFromClient <= voiceVolume + 15`, guarding the
// direct-speech branch at plugin.cpp:546 and repeated as a TeamSpeak-level mute
// at plugin.cpp:81.
//
// At TFAR's stock ranges it never binds — curveGain's own tail cuts at 1.25x the
// range, which is inside range+15 until the range passes 60 m:
//
//	whisper  5 m -> curve 6.25 m, gate 20 m
//	normal  20 m -> curve 25 m,   gate 35 m
//	yelling 60 m -> curve 75 m,   gate 75 m   (they coincide)
//
// Keep it anyway. It is upstream code, it reads the range *before* vehicle
// isolation shrinks it, and SpeakRangeScale can lift the range past 60 m — at
// which point the gate is what stops a speaker. TestTheAudibilityGateStillBinds
// exercises that case so this does not get deleted as unreachable.
const audibleMargin = 15.0

// SpeakGain resolves VoiceVolume to a linear gain on the direct path, matching
// TFAR's applyGain(voiceVolumeMultiplifier). An absent field is unity, so an
// integration that does not model this never mutes anyone; a negative one is
// nobody's intent and is treated the same.
//
// Unlike RadioVolume, 0 is *not* folded in with those: it is the documented way
// to silence a unit's voice, and rounding it up to unity turns a deliberate mute
// into full volume.
func (p Player) SpeakGain() float64 { return speakGain(p.VoiceVolume) }

// SpeakGain is Self's equivalent of Player.SpeakGain.
func (s Self) SpeakGain() float64 { return speakGain(s.VoiceVolume) }

func speakGain(v *float64) float64 {
	if v == nil || *v < 0 {
		return 1
	}
	return *v
}

// volumeAttenuation mirrors TFAR's helpers::volumeAttenuation (ts/src/helpers.hpp):
// full volume within 1 m, then an exponential (dB-linear) falloff, with a hard
// cutoff once the gain drops below 0.001. maxDist is the speaker's speak range in
// meters.
//
// Note maxDist is a *curve parameter, not a cutoff*: the 0.001 floor is only
// reached at 2x maxDist, so this alone keeps a speaker faintly audible well past
// their nominal range.
//
// This is not what the direct path renders — see curveGain, which is the sampled
// version upstream actually plays and which cuts at 1.25x maxDist. What is left
// here are the two callers that use the analytic curve directly: the acoustic hop
// to a loudspeaker, and the vehicle-isolation term.
func volumeAttenuation(d, maxDist float64) float64 {
	if d <= 1 {
		return 1
	}
	gain := math.Pow(10, ((d/(maxDist*2))*-60)/20)
	if gain < 0.001 {
		return 0
	}
	return math.Min(1, gain)
}

// TFAR's direct-speech level does not come from volumeAttenuation directly. On
// the ordinary on-foot path the scalar call is commented out (plugin.cpp:554-557)
// and the buffer is processed at gain 1.0 (:564, :566) — every bit of distance
// attenuation happens inside applyILD, which hands X3DAudio a 25-point volume
// curve sampled from volumeAttenuation (helpers.cpp:112-143) and takes the
// resulting stereo matrix as the ear gains.
//
// That indirection is not cosmetic, because the curve is not the function. Its
// last four points compress distances out to 1.6x the speak range into normalized
// 1.05-1.20, and its final point is {1.25, 0.0} — so a speaker goes silent at
// 1.25x their range, well before volumeAttenuation's own 2x floor and (for
// whisper and normal) before the +15 m gate. Effective reach is therefore
// 6.25 / 25 / 75 m, not the 10 / 35 / 75 you get from the analytic curve.
const (
	// curvePoints is the number of points in that curve.
	curvePoints = 25
	// curveCutoff is the normalized distance of its final, zero-valued point.
	curveCutoff = 1.25
)

// curvePoint returns the i-th curve point as (normalized distance, gain),
// transcribed from helpers.cpp:113-138. It is built per maxDist rather than
// precomputed as constants: although volumeAttenuation(x*maxDist, maxDist) is
// 10^(-1.5x) and so independent of maxDist for most of the range, its `d <= 1`
// unity clamp is in absolute metres, which genuinely flattens the low end of the
// whisper curve (at maxDist 5 the first four points all land inside 1 m).
func curvePoint(i int, maxDist float64) (norm, gain float64) {
	// The step upstream samples at: 1/20th of the speak range, so points 1..19
	// sit exactly on the analytic curve at 0.05 intervals.
	volumePerMeter := maxDist / 20
	switch {
	case i <= 0:
		return 0, 1
	case i <= 19:
		return 0.05 * float64(i), volumeAttenuation(volumePerMeter*float64(i), maxDist)
	case i == 20:
		return 1.05, volumeAttenuation(volumePerMeter*20, maxDist)
	case i == 21:
		return 1.10, volumeAttenuation(volumePerMeter*24, maxDist)
	case i == 22:
		return 1.15, volumeAttenuation(volumePerMeter*28, maxDist)
	case i == 23:
		return 1.20, volumeAttenuation(volumePerMeter*32, maxDist)
	default:
		return curveCutoff, 0
	}
}

// curveGain evaluates that curve at distance d, interpolating linearly between
// points as X3DAudio does and holding the final zero beyond curveCutoff.
//
// This is the direct path's whole distance model. volumeAttenuation survives
// alongside it because the acoustic hop to a loudspeaker uses the analytic curve
// on its own, and because the vehicle-isolation branch needs both.
func curveGain(d, maxDist float64) float64 {
	if !(maxDist > 0) {
		return 0
	}
	n := d / maxDist
	if n <= 0 {
		return 1
	}
	if n >= curveCutoff {
		return 0
	}
	prevN, prevG := curvePoint(0, maxDist)
	for i := 1; i < curvePoints; i++ {
		curN, curG := curvePoint(i, maxDist)
		if n <= curN {
			if curN <= prevN {
				return curG
			}
			return prevG + (n-prevN)/(curN-prevN)*(curG-prevG)
		}
		prevN, prevG = curN, curG
	}
	return 0
}

func distance(a, b Vec3) float64 {
	dx := a[0] - b[0]
	dy := a[1] - b[1]
	dz := a[2] - b[2]
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}
