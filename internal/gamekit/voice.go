package gamekit

import (
	"strings"

	"github.com/ilbinek/tbdspeak-plugin-kit/abi"
	"github.com/ilbinek/tbdspeak-plugin-kit/kit"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
	"github.com/ilbinek/tbdspeak-tfar/internal/tfar"
)

// paths is every way the player hears somebody. The direct one is always
// there: at gain 0 it is what keeps somebody out of reach silent, where nobody
// at all would be heard as in a channel.
func (g *Game) paths(self gamevoice.Self, p gamevoice.Player, heard gamevoice.Reception) []kit.Path {
	direct := kit.Path{Key: "direct", Gain: heard.DirectGain, Left: 1, Right: 1, LowPass: heard.DirectLowPassHz}
	if g.Directional {
		place(&direct, gamevoice.Spatialize(self, p), 1)
	}
	out := append([]kit.Path{direct}, radioPaths(heard.Radios)...)
	out = append(out, g.loudPaths(self, heard.Speakers)...)
	if ic := heard.Intercom; ic != nil {
		out = append(out, kit.Path{Key: "ic", Effect: abi.EffectIntercom, Gain: ic.Gain})
	}
	return out
}

func place(p *kit.Path, s gamevoice.Spatial, gain float64) {
	p.Left, p.Right = s.LeftGain*gain, s.RightGain*gain
	p.LeftDelay, p.RightDelay = 0, 0
	switch s.OnFarEar {
	case -1:
		p.LeftDelay = s.ITDSamples
	case 1:
		p.RightDelay = s.ITDSamples
	}
}

// radioPaths is one path for each of the player's radios that receives.
func radioPaths(radios []gamevoice.RadioPath) []kit.Path {
	var out []kit.Path
	for _, r := range radios {
		out = append(out, kit.Path{Key: radioKey(r.ID, r.Frequency), Effect: effect(r.Kind, r.Subtype), Ear: ear(r.Stereo), Gain: r.Volume, Noise: r.ErrorLevel})
	}
	return out
}

// loudPaths is the radios playing out loud in the world.
func (g *Game) loudPaths(self gamevoice.Self, speakers []gamevoice.SpeakerRadioPath) []kit.Path {
	var out []kit.Path
	for _, s := range speakers {
		p := kit.Path{Key: "sp:" + s.ID + ":" + s.Frequency, Effect: abi.EffectLoudspeaker, Gain: 1, Left: s.Gain, Right: s.Gain, Noise: s.ErrorLevel, LowPass: s.LowPassHz}
		if g.Directional {
			place(&p, gamevoice.SpatializeAt(self.Pos, self.Dir, s.Pos, gamevoice.Vec3{}), s.Gain)
		}
		out = append(out, p)
	}
	return out
}

// ownVoice is the player's own transmission coming back out of other radios.
// With the setting off only those they do not carry.
func (g *Game) ownVoice(st *gamevoice.State, mine tfar.PeerState, prop gamevoice.Propagation) []kit.Path {
	radios, speakers := st.Radios, st.SpeakerRadios
	if !g.HearSelf {
		radios, speakers = nil, gamevoice.ForeignSpeakers(speakers, st.Self.Nickname)
	}
	heard := gamevoice.HearSelf(st.Self, radios, mine.Frequencies(), mine.Kinds(), mine.Ranges(), speakers, st.Antennas, prop)
	return append(radioPaths(heard.Radios), g.loudPaths(st.Self, heard.Speakers)...)
}

func effect(kind, subtype string) uint8 {
	if strings.EqualFold(subtype, "airborne") {
		return abi.EffectAirborne
	}
	switch kind {
	case "lr":
		return abi.EffectLongRange
	case "dd":
		return abi.EffectDiver
	}
	return abi.EffectShortWave
}

func ear(stereo string) uint8 {
	switch stereo {
	case "left":
		return abi.EarLeft
	case "right":
		return abi.EarRight
	}
	return abi.EarBoth
}

// radioKey names one of the player's radios: by its id, as two can be on one
// frequency.
func radioKey(id, frequency string) string {
	if id != "" {
		return "ri:" + id
	}
	return "r:" + frequency
}

func audible(r gamevoice.Reception) bool {
	return r.DirectGain > 0 || len(r.Radios) > 0 || len(r.Speakers) > 0 || r.Intercom != nil
}

// ---- clicks ----

// click is how one radio clicks when it is keyed or let go.
type click struct {
	ear                 uint8
	volume              float64
	model, family, kind string
}

// receivedOn is the player's radios that receive somebody. The click is that
// of the sender's radio, in the ear of the player's. Radios playing out loud
// and intercoms do not click.
func receivedOn(heard gamevoice.Reception) map[string]click {
	if len(heard.Radios) == 0 {
		return nil
	}
	m := make(map[string]click, len(heard.Radios))
	for _, r := range heard.Radios {
		m[radioKey(r.ID, r.Frequency)] = click{ear: ear(r.Stereo), volume: r.Volume, model: r.TxModel, kind: r.Kind}
	}
	return m
}

// keyedRadios is the radios the player is sending on.
func keyedRadios(radios []gamevoice.Radio) map[string]click {
	m := map[string]click{}
	for _, r := range radios {
		if r.PTT && r.Frequency != "" {
			m[radioKey(r.ID, r.Frequency)] = click{ear: ear(r.Stereo), volume: gamevoice.RadioVolume(r.Volume), model: r.Class, family: r.Subtype, kind: r.Kind}
		}
	}
	return m
}

// clickList collects a tick's clicks. Each change is a group of its own, so
// that two radios of one kind on one frequency click once.
type clickList struct {
	all   []kit.Click
	group uint16
}

func (l *clickList) changed(before, now map[string]click, own bool) {
	l.group++
	for k, c := range now {
		if _, ok := before[k]; !ok {
			l.add(c, true, own)
		}
	}
	for k, c := range before {
		if _, ok := now[k]; !ok {
			l.add(c, false, own)
		}
	}
}

func (l *clickList) add(c click, start, own bool) {
	l.all = append(l.all, kit.Click{Start: start, Own: own, Ear: c.ear, Group: l.group, Volume: c.volume, Model: c.model, Family: c.family, Kind: c.kind})
}
