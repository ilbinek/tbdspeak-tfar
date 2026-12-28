package tfar

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// PluginID is the name TFAR players know each other's messages by, whether
// their side of it is the TFAR plugin or built into TBDSpeak.
const PluginID = "tfar"

// PeerState is what the others need to know of a player to hear them right:
// what they send on, and how loud they speak. It is the plugin state of
// PluginID. What they listen to is not in it: that is the server's business,
// and in the voice route.
type PeerState struct {
	// SpeakDistance is how far their voice carries in metres (whispering,
	// normal, yelling), 0 when nobody said.
	SpeakDistance float64   `json:"speak,omitempty"`
	Sending       []Sending `json:"tx,omitempty"`
}

// Sending is one radio being keyed.
type Sending struct {
	Frequency string `json:"f"`
	// Range is how far it reaches in metres, 0 when nobody said.
	Range float64 `json:"r,omitempty"`
	// Kind is sw, lr or dd: a radio does not play what it sends itself.
	Kind string `json:"k,omitempty"`
	// Model is its class name in the game, which is what its click sounds by.
	Model string `json:"m,omitempty"`
}

// Bounds on a state, for what is sent and for what arrives: it is read by every
// other player in the channel, and anybody can send one.
const (
	maxSending     = 16
	maxStateString = 64
	maxState       = 4 << 10 // bytes; what the server takes
)

// PeerStateOf is the player's own, from their radios and how far they speak.
//
// A frequency is in it once: of two radios keyed on one, the one that reaches
// further stands for both, with its kind and model. The transmission left on
// both, so the longer reach is what decides whether somebody far away hears it.
func PeerStateOf(radios []gamevoice.Radio, speakDistance float64) PeerState {
	p := PeerState{SpeakDistance: speakDistance}
	for _, r := range radios {
		if r.Frequency == "" || !r.PTT {
			continue
		}
		tx := Sending{Frequency: r.Frequency, Range: r.Range, Kind: r.Kind, Model: r.Class}
		i := slices.IndexFunc(p.Sending, func(o Sending) bool { return o.Frequency == tx.Frequency })
		switch {
		case i < 0:
			p.Sending = append(p.Sending, tx)
		case tx.Range > p.Sending[i].Range:
			p.Sending[i] = tx
		}
	}
	return p.bounded()
}

// Encode is the state as it is sent. An empty one is no bytes at all, like that
// of somebody who runs TFAR and is in no mission.
func (p PeerState) Encode() []byte {
	p = p.bounded()
	if p.SpeakDistance == 0 && len(p.Sending) == 0 {
		return nil
	}
	for {
		b, err := json.Marshal(p)
		if err != nil {
			return nil // strings and finite numbers always encode
		}
		if len(b) <= maxState || len(p.Sending) == 0 {
			return b
		}
		p.Sending = p.Sending[:len(p.Sending)-1]
	}
}

// DecodePeerState reads what somebody else sent. It can be anything, and what
// makes no sense is a player who sends on nothing.
func DecodePeerState(b []byte) PeerState {
	var p PeerState
	if len(b) == 0 || json.Unmarshal(b, &p) != nil {
		return PeerState{}
	}
	return p.bounded()
}

// bounded is p with every number finite and not negative, and nothing longer
// than anybody needs. Both ends of a net cut a frequency alike, so two radios
// on one over-long frequency still meet.
func (p PeerState) bounded() PeerState {
	p.SpeakDistance = metres(p.SpeakDistance)
	var tx []Sending
	for _, s := range p.Sending {
		if s.Frequency == "" {
			continue
		}
		if len(tx) == maxSending {
			break
		}
		tx = append(tx, Sending{Frequency: clip(s.Frequency), Range: metres(s.Range), Kind: clip(s.Kind), Model: clip(s.Model)})
	}
	p.Sending = tx
	return p
}

func metres(v float64) float64 {
	if !(v > 0) || math.IsInf(v, 1) {
		return 0
	}
	return v
}

func clip(s string) string {
	s = strings.ToValidUTF8(s, "?")
	if utf8.RuneCountInString(s) <= maxStateString {
		return s
	}
	return string([]rune(s)[:maxStateString])
}

// Frequencies is what they send on.
func (p PeerState) Frequencies() []string {
	var out []string
	for _, s := range p.Sending {
		out = append(out, s.Frequency)
	}
	return out
}

// Ranges, Kinds and Models are the radios sending on each frequency, as
// gamevoice.Hear and HearSelf want them.
func (p PeerState) Ranges() map[string]float64 {
	m := make(map[string]float64, len(p.Sending))
	for _, s := range p.Sending {
		m[s.Frequency] = s.Range
	}
	return m
}

func (p PeerState) Kinds() map[string]string {
	return p.named(func(s Sending) string { return s.Kind })
}

func (p PeerState) Models() map[string]string {
	return p.named(func(s Sending) string { return s.Model })
}

func (p PeerState) named(of func(Sending) string) map[string]string {
	m := make(map[string]string, len(p.Sending))
	for _, s := range p.Sending {
		if v := of(s); v != "" {
			m[s.Frequency] = v
		}
	}
	return m
}

// Tell gives a player of the game what their state says; the ranges go to Hear
// by themselves.
func (p PeerState) Tell(to *gamevoice.Player) (ranges map[string]float64) {
	to.TxFrequencies, to.TxKinds, to.TxModels = p.Frequencies(), p.Kinds(), p.Models()
	to.SpeakDistance = p.SpeakDistance
	return p.Ranges()
}

// Monitored is the frequencies a player's radios receive, each once.
func Monitored(radios []gamevoice.Radio) []string {
	var out []string
	for _, r := range radios {
		if r.Frequency != "" && !slices.Contains(out, r.Frequency) {
			out = append(out, r.Frequency)
		}
	}
	return out
}
