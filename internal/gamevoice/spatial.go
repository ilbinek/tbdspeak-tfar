package gamevoice

import "math"

// sampleRate is TBDSpeak's, duplicated here so this package stays free of
// dependencies.
const sampleRate = 48000

// Spatialization constants. headRadius/speedOfSound feed the Woodworth ITD
// model; the voice-cone values mirror TFAR's emitter cone (ts/src/helpers.cpp:
// inner 90°, outer 135°, inner volume 1.8, outer 1.0).
const (
	headRadius   = 0.0875 // metres, average human head radius
	speedOfSound = 343.0  // m/s

	coneHalfInner = 45.0 * math.Pi / 180 // half of TFAR's 90° inner cone
	coneHalfOuter = 67.5 * math.Pi / 180 // half of TFAR's 135° outer cone
	coneInnerGain = 1.8
	coneOuterGain = 1.0

	// rearFloor damps sources behind the listener to hint front/back, a cue the
	// spectral HRTF (which we don't port) would otherwise provide. Conservative:
	// down to 0.85 directly behind, unity in front.
	rearFloor = 0.85

	// panFarFloor is the level the far ear drops to for a hard-panned source
	// (~−14 dB). We use a balance law — the near ear stays at unity — rather than
	// an equal-power law, so a centred source keeps full level in both ears and
	// doesn't regress against the old mono playback. The interaural time delay
	// (ITD) carries most of the lateralisation anyway.
	panFarFloor = 0.2
)

// centerGain is the level for a centred (in-head) source: full to each ear, the
// same as the previous mono playout duplicated across both channels.
const centerGain = 1.0

// Spatial holds the per-speaker directional rendering parameters the audio
// engine applies on top of the scalar game gain (distance/radio). The pan gains
// already fold in the emitter voice cone, so the engine just multiplies them by
// its scalar chain (master × user × game × duck).
type Spatial struct {
	LeftGain   float64 // pan + cone gain, left ear (centred = 1.0, full)
	RightGain  float64 // pan + cone gain, right ear
	ITDSamples float64 // interaural delay magnitude, in samples
	OnFarEar   int     // which ear is delayed: -1 left, +1 right, 0 none
}

// Centered is the neutral, in-head placement: equal level to both ears, no
// delay. Used for non-directional sources (radio, no game data) and to reset a
// speaker that left the game state.
func Centered() Spatial {
	return Spatial{LeftGain: centerGain, RightGain: centerGain}
}

// Spatialize computes how a remote player's direct speech should be placed for
// the local listener, given both players' positions and headings. It mirrors
// TFAR's direct-voice spatial chain (azimuth level panning + interaural time
// delay + emitter voice cone) in the horizontal plane — the TFAR bridge carries
// heading only, so there is no elevation.
//
// Spatialize places direct speech and speaker-mode radios; ordinary radio paths
// are mixed separately and rendered in-head by the engine (see
// gamevoice.Reception). When a speaker is heard both in-world and over radio,
// the two coexist: the direct path stays positional while each radio path is
// centred.
func Spatialize(self Self, p Player) Spatial {
	// Spectators hear each other in-head: no positional processing among the
	// dead (they share a comms channel, not in-world placement).
	// A listener whose coordinate frame is unusable is in the same position:
	// there is nothing to pan against. See Self.Unpositioned.
	if self.Unpositioned || (!self.IsAlive && !p.IsAlive) {
		return Centered()
	}
	return SpatializeAt(self.Pos, self.Dir, p.Pos, p.Dir)
}

// SpatializeAt is the placement itself, for any emitter with a position and an
// optional facing — a talking player, or a radio playing out loud. A zero
// emitter direction simply gets no voice-cone boost, which is what a lump of
// hardware should get.
func SpatializeAt(selfPos, selfDir, emitterPos, emitterDir Vec3) Spatial {
	// Listener basis in the horizontal plane. selfDir is a heading unit vector
	// [sin h, cos h, 0] (see arma/tfar bridge dirVec); right is forward rotated
	// 90° clockwise → east when facing north.
	fx, fy := selfDir[0], selfDir[1]
	flen := math.Hypot(fx, fy)
	relx, rely := emitterPos[0]-selfPos[0], emitterPos[1]-selfPos[1]
	hd := math.Hypot(relx, rely)
	if flen < 1e-6 || hd < 1e-6 {
		// No heading or co-located: nothing to pan by.
		return coneScaled(Centered(), selfPos, emitterPos, emitterDir)
	}
	fx, fy = fx/flen, fy/flen
	rx, ry := fy, -fx // right vector
	nx, ny := relx/hd, rely/hd

	lateral := clamp(nx*rx+ny*ry, -1, 1) // +1 = hard right
	frontal := nx*fx + ny*fy             // +1 = dead ahead, −1 = behind

	// Balance pan: near ear at unity, far ear fades toward panFarFloor with the
	// lateral offset. Centred → both ears full.
	far := panFarFloor + (1-panFarFloor)*(1-math.Abs(lateral))
	left, right := centerGain, centerGain
	if lateral > 0 { // source to the right → left is the far ear
		left = far
	} else if lateral < 0 {
		right = far
	}

	// Rear damping: gently fade toward rearFloor as the source moves behind.
	if frontal < 0 {
		damp := 1 + frontal*(1-rearFloor) // frontal −1 → rearFloor, 0 → 1
		left *= damp
		right *= damp
	}

	// Voice cone: louder when the speaker faces the listener.
	cone := coneGain(selfPos, emitterPos, emitterDir)
	left *= cone
	right *= cone

	// Woodworth interaural time difference; the contralateral (far) ear lags.
	alpha := math.Asin(lateral) // angle off the median plane, ±π/2
	itd := (headRadius / speedOfSound) * (math.Abs(alpha) + math.Sin(math.Abs(alpha)))
	farEar := 0
	switch {
	case lateral > 0: // source on the right → delay the left ear
		farEar = -1
	case lateral < 0:
		farEar = 1
	}

	return Spatial{
		LeftGain:   left,
		RightGain:  right,
		ITDSamples: itd * sampleRate,
		OnFarEar:   farEar,
	}
}

// coneScaled applies only the voice cone to an otherwise centred placement (used
// when we can't pan but the emitter directivity still applies).
func coneScaled(s Spatial, selfPos, emitterPos, emitterDir Vec3) Spatial {
	cone := coneGain(selfPos, emitterPos, emitterDir)
	s.LeftGain *= cone
	s.RightGain *= cone
	return s
}

// coneGain mirrors TFAR's emitter voice cone: full boost while the speaker faces
// the listener, fading to unity past the outer cone. Returns 1 when the
// emitter's heading is unknown — which is also what a directionless object like
// a radio in speaker mode gets.
func coneGain(selfPos, emitterPos, emitterDir Vec3) float64 {
	ex, ey := emitterDir[0], emitterDir[1]
	elen := math.Hypot(ex, ey)
	tx, ty := selfPos[0]-emitterPos[0], selfPos[1]-emitterPos[1] // emitter → listener
	tlen := math.Hypot(tx, ty)
	if elen < 1e-6 || tlen < 1e-6 {
		return coneOuterGain
	}
	ex, ey = ex/elen, ey/elen
	tx, ty = tx/tlen, ty/tlen
	angle := math.Acos(clamp(ex*tx+ey*ty, -1, 1))
	switch {
	case angle <= coneHalfInner:
		return coneInnerGain
	case angle >= coneHalfOuter:
		return coneOuterGain
	default:
		f := (angle - coneHalfInner) / (coneHalfOuter - coneHalfInner)
		return coneInnerGain + f*(coneOuterGain-coneInnerGain)
	}
}

func clamp(v, lo, hi float64) float64 {
	return math.Min(math.Max(v, lo), hi)
}
