package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ilbinek/tbdspeak-plugin-kit/kit"
	"github.com/ilbinek/tbdspeak-tfar/internal/extlink"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamekit"
)

// helloTimeout is how long a connection has to say it is the extension.
const helloTimeout = 2 * time.Second

// unknownDLL is what TS_INFO VERSION answers before the extension has said its
// own.
const unknownDLL = "TBDSpeak-TFAR"

// link is the connection to the extension DLL. Several may be open: an Arma
// that crashed leaves one behind, so the newest to say hello is the one.
type link struct {
	conn    *kit.Conn
	version string
	seq     uint32
	// askConfig is whether the DLL answers DFRAME with NEEDCFG, which has
	// TFAR send its settings again.
	askConfig bool
	// waiting are the connections that have not said hello, and since when.
	waiting map[*kit.Conn]time.Time
	started time.Time
}

func (g *game) connected(c *kit.Conn) { g.link.waiting[c] = g.Now }

func (g *game) disconnected(c *kit.Conn) {
	delete(g.link.waiting, c)
	if g.link.conn == c {
		g.link.conn, g.link.version, g.joinErr = nil, "", ""
		kit.Infof("Arma has disconnected.")
		kit.Redraw()
	}
}

func (g *game) message(c *kit.Conn, m kit.Message) {
	g.Now = m.At
	if g.link.started.IsZero() {
		g.link.started = m.At
	}
	if _, ok := g.link.waiting[c]; ok {
		g.hello(c, m)
		return
	}
	if g.link.conn != c || !m.Binary {
		return // replaced, or a text message: skipped, by rule
	}
	f, err := extlink.Unmarshal(m.Data)
	if err != nil {
		return
	}
	switch f.Type {
	case extlink.TypeAsync:
		s, err := extlink.DecodeString(f.Payload)
		if err != nil {
			g.debug.unknown++
			return
		}
		g.debug.async++
		if f.Flags&extlink.FlagReplay != 0 {
			if g.debug.replayed++; !replayable(s) {
				return
			}
		}
		g.debug.note(m.At, "says", s, "")
		g.tfar.Handle(s, m.At)
	case extlink.TypeRequest:
		s, err := extlink.DecodeString(f.Payload)
		if err != nil {
			g.debug.unknown++
			return
		}
		answer := g.tfar.Handle(s, m.At)
		g.send(extlink.TypeReply, extlink.EncodeReply(extlink.Reply{ReqSeq: f.Seq, Text: answer}))
		g.debug.answered(time.Since(m.At))
		g.debug.note(m.At, "asks", s, answer)
	case extlink.TypeArgs:
		// Nothing in TFAR uses these; no answer would hold up the game.
		g.send(extlink.TypeReply, extlink.EncodeReply(extlink.Reply{ReqSeq: f.Seq}))
	case extlink.TypePing:
		g.send(extlink.TypePong, nil)
	default:
		g.debug.unknown++
	}
	// A radio key opens the microphone, and waiting for the next tick would
	// cut off the first syllable.
	select {
	case <-g.tfar.Wake():
		g.step(m.At)
	default:
	}
}

// hello takes a connection's first message, which has to be the extension's
// greeting.
func (g *game) hello(c *kit.Conn, m kit.Message) {
	delete(g.link.waiting, c)
	f, err := extlink.Unmarshal(m.Data)
	if err != nil || !m.Binary || f.Type != extlink.TypeHello {
		c.Close()
		return
	}
	h, err := extlink.DecodeHello(f.Payload)
	if err != nil {
		c.Close()
		return
	}
	old := g.link.conn
	g.link.conn, g.link.version, g.link.seq = c, h.Version, 0
	g.link.askConfig = g.tfar.NeedConfig()
	g.send(extlink.TypeHelloAck, extlink.EncodeHelloAck(extlink.HelloAck{
		Proto: min(h.Proto, extlink.Proto), ClientVersion: g.app, Options: canned(g.link.askConfig),
	}))
	if old != nil {
		old.Close()
		kit.Infof("Arma has connected again (%s).", h.Version)
	} else {
		kit.Infof("Arma has connected (%s).", h.Version)
	}
	kit.Redraw()
}

func (g *game) send(t extlink.Type, payload []byte) {
	l := &g.link
	if l.conn == nil {
		return
	}
	l.seq++
	b, err := extlink.Marshal(extlink.Frame{Type: t, Seq: l.seq, TS: uint64(g.Now.Sub(l.started)), Payload: payload})
	if err != nil {
		kit.Warnf("A message to Arma was dropped: %v", err)
		return
	}
	_ = l.conn.Send(b) // a connection that has gone is announced by itself
}

// canned are the answers the DLL gives without asking.
func canned(askConfig bool) extlink.Options {
	o := extlink.Options{Canned: map[string]string{}}
	if askConfig {
		o.Canned["DFRAME"] = "NEEDCFG"
	}
	return o.Clamped()
}

// linkTick keeps the DLL's answers in step and drops connections that never
// said what they are.
func (g *game) linkTick() {
	for c, since := range g.link.waiting {
		if g.Now.Sub(since) > helloTimeout {
			delete(g.link.waiting, c)
			c.Close()
		}
	}
	if ask := g.tfar.NeedConfig(); g.link.conn != nil && ask != g.link.askConfig {
		g.link.askConfig = ask
		g.send(extlink.TypeSetOptions, extlink.EncodeOptions(canned(ask)))
	}
}

// replayable says whether something the DLL sends again after reconnecting is
// worth having: what TFAR says once is, what it repeats within a moment is not,
// and an old key press would key a radio.
func replayable(s string) bool {
	verb, _, _ := strings.Cut(s, "\t")
	switch strings.TrimSuffix(verb, "~") {
	case "SETCFG", "VERSION", "RadioTwrAdd", "RadioTwrDel", "SPEAKERS":
		return true
	}
	return false
}

// answers is what TS_INFO asks: about the server, whether in a mission or not.
type answers struct{ g *game }

func (a answers) ServerName() string { return kit.Server().Name }
func (a answers) ServerUID() string  { return kit.Server().Fingerprint }

func (a answers) ChannelID() string {
	if me, ok := kit.Me(); ok && me.Channel != 0 {
		return strconv.FormatUint(me.Channel, 10)
	}
	return ""
}

func (a answers) ChannelName() string {
	if me, ok := kit.Me(); ok {
		if ch := gamekit.Channel(me.Channel); ch != nil {
			return ch.Name
		}
	}
	return ""
}

func (a answers) Version() string {
	if a.g.link.version == "" {
		return unknownDLL
	}
	return a.g.link.version
}

// logf is the parser's log. Its dumps of the raw fields are for its author.
func logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if strings.HasPrefix(line, "raw ") {
		kit.Debugf("%s", line)
		return
	}
	kit.Infof("%s", line)
}
