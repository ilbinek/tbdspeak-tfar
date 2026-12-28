package gamevoice

import (
	"math"
	"testing"
)

// facing builds an alive local listener at the origin looking along a compass
// heading (degrees clockwise from north), matching the bridge's dirVec encoding.
func facing(deg float64) Self {
	r := deg * math.Pi / 180
	return Self{Pos: Vec3{0, 0, 0}, IsAlive: true, Dir: Vec3{math.Sin(r), math.Cos(r), 0}}
}

// at builds an alive remote speaker at a world position with an optional heading.
func at(pos Vec3, headingDeg ...float64) Player {
	p := Player{Pos: pos, IsAlive: true, SpeakDistance: 20}
	if len(headingDeg) > 0 {
		r := headingDeg[0] * math.Pi / 180
		p.Dir = Vec3{math.Sin(r), math.Cos(r), 0}
	}
	return p
}

func TestPanLeftRight(t *testing.T) {
	self := facing(0) // looking north; +x is to the right (east)

	right := Spatialize(self, at(Vec3{10, 0, 0}))
	if right.RightGain <= right.LeftGain {
		t.Fatalf("speaker to the east should pan right: L=%v R=%v", right.LeftGain, right.RightGain)
	}
	if right.OnFarEar != -1 {
		t.Fatalf("right-side source should delay the left (far) ear, got OnFarEar=%d", right.OnFarEar)
	}

	left := Spatialize(self, at(Vec3{-10, 0, 0}))
	if left.LeftGain <= left.RightGain {
		t.Fatalf("speaker to the west should pan left: L=%v R=%v", left.LeftGain, left.RightGain)
	}
	if left.OnFarEar != 1 {
		t.Fatalf("left-side source should delay the right (far) ear, got OnFarEar=%d", left.OnFarEar)
	}
}

func TestPanCenteredAhead(t *testing.T) {
	self := facing(0)
	ahead := Spatialize(self, at(Vec3{0, 10, 0}))
	if math.Abs(ahead.LeftGain-ahead.RightGain) > 1e-9 {
		t.Fatalf("source dead ahead should be centred: L=%v R=%v", ahead.LeftGain, ahead.RightGain)
	}
	if ahead.OnFarEar != 0 || ahead.ITDSamples != 0 {
		t.Fatalf("source dead ahead should have no ITD: far=%d itd=%v", ahead.OnFarEar, ahead.ITDSamples)
	}
}

func TestRearDamping(t *testing.T) {
	self := facing(0)
	ahead := Spatialize(self, at(Vec3{0, 10, 0}))
	behind := Spatialize(self, at(Vec3{0, -10, 0}))
	// Both are laterally centred, but the one behind is attenuated.
	if behind.LeftGain >= ahead.LeftGain {
		t.Fatalf("source behind should be quieter than ahead: behind=%v ahead=%v",
			behind.LeftGain, ahead.LeftGain)
	}
}

func TestHeadingRotatesPan(t *testing.T) {
	// A speaker due north of the listener pans right when the listener faces west
	// (north is then on the listener's right).
	self := facing(270) // facing west
	north := Spatialize(self, at(Vec3{0, 10, 0}))
	if north.RightGain <= north.LeftGain {
		t.Fatalf("facing west, a northern source should pan right: L=%v R=%v",
			north.LeftGain, north.RightGain)
	}
}

func TestVoiceConeFacing(t *testing.T) {
	self := facing(0)
	pos := Vec3{0, 10, 0}                    // speaker 10 m north
	toward := Spatialize(self, at(pos, 180)) // speaker facing south, toward listener
	away := Spatialize(self, at(pos, 0))     // speaker facing north, away
	if toward.LeftGain <= away.LeftGain || toward.RightGain <= away.RightGain {
		t.Fatalf("a speaker facing the listener should be louder: toward=%v away=%v",
			toward, away)
	}
}

// TestDirectStaysSpatialWithRadio pins the multi-path behaviour: a speaker who
// is both nearby (heard directly) and keying a monitored radio still gets a
// positional direct placement from Spatialize. The radio path is centred
// separately by the engine, not by Spatialize.
func TestDirectStaysSpatialWithRadio(t *testing.T) {
	self := aliveSelf(Vec3{0, 0, 0}, "52.1")
	self.Dir = Vec3{0, 1, 0} // facing north; +x is to the right (east)
	// Speaker 10 m east, also transmitting on the monitored frequency.
	sp := Spatialize(self, speaker(10, 20, "52.1"))
	if sp.RightGain <= sp.LeftGain {
		t.Fatalf("direct path must stay positional even with radio: L=%v R=%v",
			sp.LeftGain, sp.RightGain)
	}
}

func TestSpectatorsAreInHead(t *testing.T) {
	// Two spectators with distinct frozen positions still hear each other
	// centred — no positional processing among the dead.
	self := Self{Pos: Vec3{0, 0, 0}, IsAlive: false, Dir: Vec3{0, 1, 0}}
	other := Player{Pos: Vec3{10, 0, 0}, IsAlive: false, SpeakDistance: 20}
	if sp := Spatialize(self, other); sp != Centered() {
		t.Fatalf("spectator-to-spectator must be in-head: got %+v, want %+v", sp, Centered())
	}
}

func TestITDWithinHeadBounds(t *testing.T) {
	self := facing(0)
	// Hard right: maximum interaural delay, ~31 samples at 48 kHz.
	hard := Spatialize(self, at(Vec3{10, 0, 0}))
	maxSamples := (headRadius / speedOfSound) * (math.Pi/2 + 1) * sampleRate
	if hard.ITDSamples <= 0 || hard.ITDSamples > maxSamples+1e-6 {
		t.Fatalf("ITD out of range: %v (max %v)", hard.ITDSamples, maxSamples)
	}
}
