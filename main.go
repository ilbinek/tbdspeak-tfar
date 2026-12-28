// The TFAR plugin: Task Force Arrowhead Radio for Arma 3.
//
// Arma's extension DLL connects to the listener "arma" and forwards every
// string TFAR gives it (link.go; package extlink). Package tfar makes a mission's
// state of them, and package gamekit what TBDSpeak does with it: who is heard
// how, the microphone, the channel, the name. Package gamevoice has the physics.
// ui.go is what the player sees.
//
// TBDSpeak has the same thing built in until this has proven itself. Tests there
// run both on the same traffic and hold them to the same result, so a change to
// one is a change to the other.
package main

import "github.com/ilbinek/tbdspeak-plugin-kit/kit"

func init() {
	var g *game
	kit.OnStart(func(i kit.Info) {
		g = newGame()
		g.app = i.App
		g.showUI()
		kit.Every(tick, g.tick)
	})
	kit.OnConnect(func(c *kit.Conn) { g.connected(c) })
	kit.OnMessage(func(c *kit.Conn, m kit.Message) { g.message(c, m) })
	kit.OnDisconnect(func(c *kit.Conn) { g.disconnected(c) })
	kit.OnServer(func() { g.ServerChanged() })
	kit.OnPeer(func(id uint32) { g.PeerChanged(id) })
	kit.OnSettings(func() {
		if g != nil {
			g.Settings()
		}
	})
}

func main() {}
