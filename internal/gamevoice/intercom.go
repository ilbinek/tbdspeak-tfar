package gamevoice

// Vehicle intercom, ported from TFAR's plugin.
//
// Intercom is the one path in this package that ignores the world entirely: no
// distance falloff, no error level, no position, no vehicle isolation and no
// underwater stage. TFAR renders it through the long-range radio effect at
// errorLevel 0, in stereo, at a flat volume, and mixes it on top of whatever
// direct speech already produced (ts/src/plugin.cpp:710-726; the position and
// waveZ members of its LISTED_INFO are literally marked //unused at
// ts/src/clientData.cpp:288-293).
//
// So a submerged crew hear each other perfectly, and a player on the external
// intercom's 20 m phone cable is at full level. The range limits for external
// intercom are enforced entirely in the addon's SQF — the plugin never sees
// them, and neither do we.

// noIntercomSlot is TFAR's "not on an intercom" sentinel. Slot 0 is a real
// channel ("Cargo" in the ACE menu), which is why a missing slot cannot simply
// decode as zero.
const noIntercomSlot = -1

// noVehicle is the magic vehicle id TFAR's addon sends for a unit that is on
// foot and not signed on to an external intercom, and for any spectator. The
// plugin compares against the literal string rather than testing for an empty
// name, so it is treated as a value here too.
const noVehicle = "no"

// Default intercom settings, matching TFAR's own (ts/src/settings.hpp:11-31),
// used when the integration reports no intercom configuration.
const (
	defaultIntercomVolume  = 0.1
	defaultIntercomDucking = 0.2
)

// Vehicle is the vehicle a unit occupies, from TFAR's vehicle descriptor
// (POS field 8, built by addons/core/functions/fnc_vehicleId.sqf).
type Vehicle struct {
	// ID is the vehicle's network id, or the mission's TFAR_vehicleIDOverride.
	// Two vehicles sharing an override string therefore share one intercom,
	// which is also how the external_intercom addon puts a dismounted player on
	// a vehicle's intercom without any plugin-side support.
	ID string `json:"id"`
	// Isolation is how much the vehicle class isolates its occupants
	// acoustically, 0..1. It attenuates and low-passes *direct speech* through
	// the hull — see vehicleIsolationLoss in reach.go. Intercom deliberately
	// never reads it: TFAR does not consult isolation for a crew channel, which
	// is what lets a sealed tank's crew still hear each other.
	Isolation float64 `json:"isolation,omitempty"`
	// TurnedOut reports a unit with its head out of the hatch. TFAR sends the
	// literal string "turnout" in place of the isolation amount, which also means
	// isolation 0 — a turned-out commander stays on the intercom at full volume
	// and additionally gets unattenuated direct speech.
	TurnedOut bool `json:"isTurnedOut,omitempty"`
	// IntercomSlot is the crew channel this unit listens on, -1 for none. A
	// pointer for the same reason as Player.CanSpeak: slot 0 is a valid channel,
	// so a field an integration omits must not read as one.
	IntercomSlot *int `json:"intercomSlot,omitempty"`
}

// slot is IntercomSlot with the "not on an intercom" default applied.
func (v *Vehicle) slot() int {
	if v == nil || v.IntercomSlot == nil {
		return noIntercomSlot
	}
	return *v.IntercomSlot
}

// present reports whether this descriptor names a vehicle at all.
func (v *Vehicle) present() bool { return v != nil && v.ID != "" && v.ID != noVehicle }

// Intercom is the local player's intercom settings. The Arma bridge resolves
// them from TFAR's SETCFG keys and restates them on every update, because the
// lowered-headset factor flips from a keybind and the sliders can move mid-mission.
type Intercom struct {
	// Enabled is TFAR's intercomEnabled, a mission-wide switch. A pointer so an
	// integration that omits it gets TFAR's default of on.
	Enabled *bool `json:"enabled,omitempty"`
	// Volume is the flat gain intercom plays at — TFAR's intercomVolume, with the
	// lowered-headset factor already folded in by the integration. Non-positive
	// falls back to the default, matching how RadioVolume treats a missing field:
	// a channel is never silently muted by an absent number.
	Volume float64 `json:"volume,omitempty"`
	// Ducking is the fraction intercom is attenuated by while a long-range
	// transmission is arriving — see the note in Hear on why it never fires.
	Ducking float64 `json:"ducking,omitempty"`
}

// resolve applies TFAR's defaults, so the zero Intercom means "as TFAR ships".
func (ic Intercom) resolve() Intercom {
	if ic.Enabled == nil {
		on := true
		ic.Enabled = &on
	}
	if ic.Volume <= 0 {
		ic.Volume = defaultIntercomVolume
	}
	if ic.Ducking == 0 {
		ic.Ducking = defaultIntercomDucking
	}
	return ic
}

func (ic Intercom) enabled() bool { return ic.Enabled == nil || *ic.Enabled }

// IntercomPath is a speaker heard over a vehicle's crew intercom. It has no
// position, no distance falloff and no error level; see the note at the top of
// this file.
type IntercomPath struct {
	VehicleID string
	Slot      int
	// Gain is the level TFAR hands to processRadioEffect: intercomVolume, with
	// the lowered-headset factor folded in upstream and the duck applied here.
	//
	// It is deliberately *not* on the same scale as RadioPath.Volume. Every radio
	// path is trimmed by 0.35 before the effect and shaped by TFAR's
	// ((v+1)/10)^4 volume curve; intercom gets neither (plugin.cpp:721 against
	// :642). See audio.IntercomGain, which converts this to a path gain the
	// engine can apply through the same trim.
	Gain float64
}

// intercomPath decides whether p is heard over the intercom, porting the block
// at the head of clientData::isOverRadio (ts/src/clientData.cpp:279-295) in the
// same order.
//
// Upstream only tests "has a vehicle" and "slot is not -1" on the *sender*,
// leaving the two equality tests to cover the listener. The nil and sentinel
// checks here are the same logic made explicit.
func intercomPath(self Self, p Player, ic Intercom) *IntercomPath {
	if !ic.enabled() {
		return nil
	}
	// The gate is on the *sender's* tangent, not ours: while they key a radio
	// nobody hears them over the intercom and they fall back to direct speech,
	// but our own PTT never stops us hearing theirs. TFAR's full_duplex setting
	// does not apply to intercom.
	if len(p.TxFrequencies) > 0 {
		return nil
	}
	mine, theirs := self.Vehicle, p.Vehicle
	if !theirs.present() || !mine.present() || theirs.ID != mine.ID {
		return nil
	}
	slot := theirs.slot()
	if slot == noIntercomSlot || slot != mine.slot() {
		return nil
	}
	return &IntercomPath{VehicleID: theirs.ID, Slot: slot, Gain: ic.resolve().Volume}
}

// duckLRVolumeThreshold is TFAR's `it.volume > 2` test expressed as a linear
// gain. The bridge has already applied the ((v+1)/10)^4 volume curve by the time
// a RadioPath exists, and the curve is monotonic, so comparing against its value
// at volume 2 — 0.3^4 — is exact for every integer setting.
const duckLRVolumeThreshold = 0.0081

// duckIntercom attenuates the intercom path while a long-range transmission from
// the same speaker is arriving above TFAR volume 2 (plugin.cpp:718-724).
//
// This is dead code, faithfully. It cannot fire upstream and it cannot fire
// here, for the same reason in both: TFAR's listed_info is per sender, an
// intercom entry is only emplaced when that sender is *not* keying a radio
// (clientData.cpp:283), and a long-range entry requires that they are — so one
// sender's list never holds both kinds at once. Setting::intercomDucking is
// therefore never read in TFAR's playback path either.
//
// It is ported literally rather than reinterpreted as a global "am I receiving
// long range right now" duck, which is what the setting's description implies
// but not what the code does.
func duckIntercom(rc *Reception, ic Intercom) {
	if rc.Intercom == nil {
		return
	}
	for _, r := range rc.Radios {
		if r.Kind == KindLR && r.Volume > duckLRVolumeThreshold {
			rc.Intercom.Gain *= 1 - ic.resolve().Ducking
			return
		}
	}
}
