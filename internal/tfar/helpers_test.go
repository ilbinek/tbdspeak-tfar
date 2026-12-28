package tfar

import (
	"time"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// The parser's tests predate the move into the client and were written against
// the extension's own wire structs and a wall clock. These aliases and helpers
// keep them readable as they were; the production code uses gamevoice's names
// and takes the time from its caller.
type (
	gameState        = gamevoice.State
	playerData       = gamevoice.Player
	radioData        = gamevoice.Radio
	antennaData      = gamevoice.Antenna
	speakerRadioData = gamevoice.SpeakerRadio
	intercomData     = gamevoice.Intercom
	spectatorData    = gamevoice.Spectator
)

// dispatch is Handle at the wall clock.
func (s *Session) dispatch(cmd string) string { return s.Handle(cmd, time.Now()) }

// buildStateNow is buildState at the wall clock.
func (s *Session) buildStateNow() gamevoice.State { return s.buildState(time.Now()) }

// fakeAnswers is an Answers with fixed values.
type fakeAnswers struct{ channel, server, version, serverUID, channelID string }

func (a fakeAnswers) ChannelName() string { return a.channel }
func (a fakeAnswers) ServerName() string  { return a.server }
func (a fakeAnswers) Version() string     { return a.version }
func (a fakeAnswers) ServerUID() string   { return a.serverUID }
func (a fakeAnswers) ChannelID() string   { return a.channelID }
