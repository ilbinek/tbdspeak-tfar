package main

import (
	"time"

	"github.com/ilbinek/tbdspeak-plugin-kit/kit"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamekit"
	"github.com/ilbinek/tbdspeak-tfar/internal/tfar"
)

const (
	tick = tfar.TickInterval
	// joinRetry is the least time between two tries to join a mission's
	// channel.
	joinRetry = time.Second
)

// game is one Arma, from its connection to what TBDSpeak is told. Everything
// happens on the plugin's one thread. What a mission does to TBDSpeak is
// package gamekit's.
type game struct {
	*gamekit.Game
	app  string // TBDSpeak's version
	link link
	tfar *tfar.Session

	// joinAt is when the mission may next be joined; joinErr was already said.
	joinAt  time.Time
	joinErr string
	joinWhy string // the same for the player

	debug debug
}

func newGame() *game {
	g := &game{Game: gamekit.New(), tfar: tfar.NewSession()}
	g.link.waiting = map[*kit.Conn]time.Time{}
	g.tfar.Logf = logf
	g.tfar.SetAnswers(answers{g})
	return g
}

func (g *game) tick(now time.Time) {
	g.Now = now
	g.linkTick()
	g.step(now)
}

// step moves the mission on: see tfar.Session.Tick.
func (g *game) step(now time.Time) {
	s := g.tfar.Tick(now)
	switch s.Action {
	case tfar.ActJoin:
		if now.Before(g.joinAt) {
			return
		}
		if err, why := g.join(s.Join); err != "" {
			g.joinAt, g.joinWhy = now.Add(joinRetry), why
			if err != g.joinErr {
				g.joinErr = err
				kit.Infof("The mission cannot be joined: %s", err)
			}
			return
		}
		g.joinErr = ""
		g.tfar.SetSessionActive(true)
	case tfar.ActLeave:
		g.Leave()
	case tfar.ActState:
		var speaking, receiving []string
		if kit.Server().Connected {
			if g.Playing {
				speaking, receiving = g.Apply(s.State)
				g.debug.look(g, s.State)
			} else {
				g.tfar.SetSessionActive(false) // the server changed: join again
			}
		}
		g.tfar.SetSpeaking(speaking)
		g.tfar.SetReceiving(receiving)
	}
}

// join starts playing, or says why not, for the log and for the player.
func (g *game) join(j tfar.JoinInfo) (err, why string) {
	if !kit.Server().Connected {
		kit.WantServer()
		return "not connected to a server", kit.T("you are not connected to a server.")
	}
	id := gamekit.ChannelNamed(j.Channel)
	if id == 0 {
		return "this server has no channel named " + j.Channel, kit.T("this server has no channel named {channel}.", "channel", j.Channel)
	}
	if err := kit.TakeVoice(); err != nil {
		return err.Error(), kit.T("something else controls the voices: another plugin, or TBDSpeak's own game integration.")
	}
	g.Begin(id, j.Channel, j.Password, j.AutoMove)
	kit.Infof("Playing with %s %s in the channel %s.", j.SourceName, j.SourceVersion, j.Channel)
	return "", ""
}
