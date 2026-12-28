// Package gamekit is what plugins for games with positions and radios share:
// what TBDSpeak is to do with one moment of a mission, a gamevoice.State. How
// the game's state gets to the plugin is the plugin's own: the TFAR plugin has
// TFAR's words for it, TBDSpeak's game API plugin has it as JSON.
//
// TBDSpeak has the same built in until the plugins have proven themselves;
// tests there hold the two to the same result.
//
// Everything happens on the plugin's one thread. The texts are translated in
// the i18n/ of each plugin that uses the package.
package gamekit

import (
	"slices"
	"strings"
	"time"

	"github.com/ilbinek/tbdspeak-plugin-kit/abi"
	"github.com/ilbinek/tbdspeak-plugin-kit/kit"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
	"github.com/ilbinek/tbdspeak-tfar/internal/tfar"
)

const (
	// moveRetry is the least time between two tries to put the player back in
	// the mission's channel.
	moveRetry = time.Second
	// strangerAfter is how long somebody in the channel may match nobody in
	// the mission before it is worth telling the player, and strangerEvery the
	// least time between two times of that.
	strangerAfter = 10 * time.Second
	strangerEvery = 15 * time.Second
)

// Game is a mission as TBDSpeak has it, from Begin to Leave.
type Game struct {
	// Now is the time of the event being handled: the plugin sets it.
	Now time.Time
	// The player's settings; see Settings.
	Directional, RadioKey, HearSelf bool

	// What there is to show: whether a mission is on, how many are in it, the
	// player included, whether it shuts the microphone, and how well the player
	// hears, 0 to 1.
	Playing bool
	Players int
	Shut    bool
	Hearing float64
	// Seen is the other players of the last moment, kept only while the
	// plugin's window is open.
	Seen []Seen

	connection uint32 // the server it is playing on
	channel    channelWanted
	moveAt     time.Time // when the player may next be put back
	open       bool

	// What the others' radios are doing, as they last said.
	peers map[uint32]tfar.PeerState
	// routeErr is why the voice route was refused, to say it once.
	routeErr string

	// The radios that were receiving somebody, and the player's own that were
	// keyed, for the clicks when that changes.
	receiving map[uint32]map[string]click
	keyed     map[string]click

	strangers map[uint32]time.Time // zero: already mentioned
	told      time.Time            // when any were
	matched   map[uint32]bool
}

// Seen is a player, and what the game's rules made of them.
type Seen struct {
	gamevoice.Player
	ID       uint32 // 0: matches nobody
	Gain     float64
	Intercom bool     // heard over one
	Radios   []string // what they send on
}

type channelWanted struct {
	name, password string
	id             uint64 // the last to have had the name
	move           bool   // the player may be moved into it
	moved          bool
}

// New is a Game without a mission.
func New() *Game {
	g := &Game{
		Hearing:   1,
		receiving: map[uint32]map[string]click{}, keyed: map[string]click{},
		strangers: map[uint32]time.Time{}, matched: map[uint32]bool{},
		peers: map[uint32]tfar.PeerState{},
	}
	g.Settings()
	return g
}

// Settings reads the player's choices again.
func (g *Game) Settings() {
	g.Directional = kit.SettingOn("directional", true)
	g.RadioKey = kit.SettingOn("radioKey", true)
	g.HearSelf = kit.SettingOn("hearSelf", true)
	// At once: the setting is all there is between the player and an open
	// microphone.
	if !g.RadioKey && g.open {
		g.setMicrophone(g.Shut, false)
	}
}

// ServerChanged ends the mission when its server has gone. The game joins the
// next one by itself.
func (g *Game) ServerChanged() {
	if c := kit.Server().Connection; c != g.connection {
		g.connection = c
		g.Leave()
	}
}

// Begin is a mission in a channel that is there, with the voices taken; or the
// same one said again. move is whether the player may be moved.
func (g *Game) Begin(id uint64, name, password string, move bool) {
	g.channel = channelWanted{name: name, password: password, id: id, move: move}
	g.Playing = true
	g.moveAt = time.Time{}
	g.holdChannel()
	kit.Redraw()
}

// ChannelName is the mission's channel.
func (g *Game) ChannelName() string { return g.channel.name }

// Leave gives everything back.
func (g *Game) Leave() {
	if g.Playing {
		kit.ReleaseVoice()
		_ = kit.SetState(nil)
		_ = kit.SetName("")
		_ = kit.SetChannel(0, "")
		kit.Infof("No longer playing.")
	}
	g.setMicrophone(false, false)
	g.Playing, g.channel, g.Hearing, g.Players = false, channelWanted{}, 1, 0
	g.Seen = nil
	kit.Redraw()
	clear(g.receiving)
	clear(g.keyed)
	clear(g.strangers)
	g.told = time.Time{}
	clear(g.matched)
}

// finder matches a game's players to the people on the server: by identity when
// the game has it, by name when it does not.
type finder struct {
	people       map[uint32]kit.Person
	self         uint32
	byName, byID map[string]uint32
}

func newFinder(people map[uint32]kit.Person, self uint32) *finder {
	f := &finder{people: people, self: self}
	f.byName = f.index(func(p kit.Person) string { return p.Name })
	return f
}

// index has the lowest id of those with the same key.
func (f *finder) index(key func(kit.Person) string) map[string]uint32 {
	m := make(map[string]uint32, len(f.people))
	for id, p := range f.people {
		k := key(p)
		if id == f.self || k == "" {
			continue
		}
		if o, ok := m[k]; !ok || id < o {
			m[k] = id
		}
	}
	return m
}

func (f *finder) find(p gamevoice.Player) (id uint32, ok bool) {
	if p.UID == "" {
		id, ok = f.byName[p.Nickname]
		return id, ok
	}
	if f.byID == nil {
		f.byID = f.index(func(p kit.Person) string { return p.UID })
	}
	id, ok = f.byID[p.UID]
	return id, ok
}

// Apply is one moment of a mission, which has begun. It returns who can be heard
// speaking, and who of them over a radio.
func (g *Game) Apply(st *gamevoice.State) (speaking, receiving []string) {
	server, people := kit.Server(), kit.People()

	if name := strings.TrimSpace(st.Self.Nickname); name != "" && people[server.Self].Name != name {
		_ = kit.SetName(name)
	}
	g.channel.move = st.AutoMoveOrDefault()
	g.holdChannel()

	mine := tfar.PeerStateOf(st.Radios, st.Self.SpeakDistance)
	g.setMicrophone(st.SelfMuted(), g.RadioKey && len(mine.Sending) > 0)
	st.Self.MonitoredFrequencies = tfar.Monitored(st.Radios)
	prop, intercom, spectator := st.PropagationOrDefault(), st.IntercomOrDefault(), st.SpectatorOrDefault()
	prop.SpeakRangeScale, prop.DirectLevelTrim = server.SpeakRangeScale, server.DirectLevelTrim
	g.publish(st, mine, prop.SpeakRangeScale)

	plan := kit.Plan{Hearing: st.Self.HearingGain(), Voices: make([]kit.Voice, 0, len(st.Players)+1)}
	if (plan.Hearing < 1) != (g.Hearing < 1) {
		if plan.Hearing < 1 {
			kit.Infof("The game has reduced your hearing: earplugs, unconsciousness or a blast.")
		} else {
			kit.Infof("Your hearing is back to normal.")
		}
	}
	g.Hearing = plan.Hearing

	who := newFinder(people, server.Self)
	var clicks clickList
	seen := make(map[uint32]bool, len(st.Players))
	watched := kit.WindowShown()
	g.Players, g.Seen = 1, nil
	for _, p := range st.Players {
		if p.Nickname != "" && p.Nickname == st.Self.Nickname {
			continue
		}
		g.Players++
		id, ok := who.find(p)
		if !ok {
			if watched {
				g.Seen = append(g.Seen, Seen{Player: p})
			}
			continue
		}
		ranges := g.peers[id].Tell(&p)
		heard := gamevoice.Hear(st.Self, p, st.Radios, ranges, st.Antennas,
			st.SpeakerRadios, intercom, prop, spectator)
		plan.Voices = append(plan.Voices, kit.Voice{ID: id, Paths: g.paths(st.Self, p, heard)})
		if watched {
			g.Seen = append(g.Seen, Seen{Player: p, ID: id, Gain: heard.DirectGain, Intercom: heard.Intercom != nil, Radios: g.peers[id].Frequencies()})
		}
		now := receivedOn(heard)
		clicks.changed(g.receiving[id], now, false)
		if len(now) == 0 {
			delete(g.receiving, id)
		} else {
			g.receiving[id] = now
		}
		seen[id] = true
		if audible(heard) && kit.Talking(id) {
			speaking = append(speaking, people[id].Name)
			if len(heard.Radios) > 0 {
				receiving = append(receiving, people[id].Name)
			}
		}
	}
	for id := range g.matched {
		if !seen[id] {
			clicks.changed(g.receiving[id], nil, false)
			delete(g.receiving, id)
			kit.Infof("%s is no longer in the mission, and is heard as in any channel.", nameOf(id))
		}
	}
	g.matched = seen
	g.noteStrangers(seen)

	if own := g.ownVoice(st, mine, prop); len(own) > 0 {
		plan.Voices = append(plan.Voices, kit.Voice{ID: server.Self, Paths: own})
	}
	keyed := keyedRadios(st.Radios)
	clicks.changed(g.keyed, keyed, true)
	g.keyed = keyed

	plan.Clicks = clicks.all
	if err := kit.SetVoices(&plan); err != nil {
		kit.Warnf("The voices could not be set: %v", err)
	}
	return speaking, receiving
}

func (g *Game) setMicrophone(shut, open bool) {
	if shut == g.Shut && open == g.open {
		return
	}
	if shut != g.Shut {
		if shut {
			kit.Infof("Your microphone is shut while you spectate: the game asked for it.")
		} else {
			kit.Infof("Your microphone is live again.")
		}
	}
	g.Shut, g.open = shut, open
	if err := kit.SetMicrophone(shut, open); err != nil {
		kit.Warnf("The microphone could not be set: %v", err)
	}
}

// ---- the channel ----

// Channel is one of the server's, nil for none.
func Channel(id uint64) *abi.Channel {
	for i, c := range kit.Server().Channels {
		if c.ID == id {
			return &kit.Server().Channels[i]
		}
	}
	return nil
}

// ChannelNamed finds a channel people can be in, 0 for none. Names are not
// unique; the lowest id wins.
func ChannelNamed(name string) uint64 {
	for _, c := range kit.Server().Channels {
		if c.Name == name && !c.Heading {
			return c.ID
		}
	}
	return 0
}

// holdChannel puts the player back into the mission's channel, unless the game
// leaves them where they are.
func (g *Game) holdChannel() {
	w := &g.channel
	if !w.move {
		return
	}
	if ch := Channel(w.id); ch == nil || ch.Name != w.name {
		id := ChannelNamed(w.name)
		if id == 0 {
			return // renamed or deleted
		}
		w.id = id
	}
	if me, ok := kit.Me(); !ok || me.Channel == w.id || g.Now.Before(g.moveAt) {
		return
	}
	g.moveAt = g.Now.Add(moveRetry)
	if w.moved {
		kit.Infof("Moving you back into %s.", w.name)
	}
	w.moved = kit.SetChannel(w.id, w.password) == nil || w.moved
}

func nameOf(id uint32) string {
	if p, ok := kit.People()[id]; ok && p.Name != "" {
		return p.Name
	}
	return "Somebody"
}

// noteStrangers tells the player, once each, of the people in the channel who match
// nobody in the mission: they are heard from everywhere at full volume, which
// is right for somebody who is not playing and looks like a fault otherwise.
func (g *Game) noteStrangers(seen map[uint32]bool) {
	me, _ := kit.Me()
	var due []uint32
	for id, p := range kit.People() {
		if id == me.ID || p.Channel != me.Channel || seen[id] {
			delete(g.strangers, id)
			continue
		}
		since, ok := g.strangers[id]
		switch {
		case !ok:
			g.strangers[id] = g.Now
		case !since.IsZero() && g.Now.Sub(since) >= strangerAfter:
			due = append(due, id)
		}
	}
	if len(due) > 0 && g.Now.Sub(g.told) >= strangerEvery {
		g.told = g.Now
		names := make([]string, len(due))
		for i, id := range due {
			names[i] = kit.People()[id].Name
		}
		// Refused when there has been too much else to say: then in a while.
		if tellStrangers(names) == nil {
			for _, id := range due {
				g.strangers[id] = time.Time{}
			}
			kit.Infof("In the channel but not in the mission: %s.", strings.Join(names, ", "))
		}
	}
	for id := range g.strangers {
		if _, ok := kit.People()[id]; !ok {
			delete(g.strangers, id)
		}
	}
}

// ---- the other players' radios ----

// PeerChanged reads what somebody's radios are doing now.
func (g *Game) PeerChanged(id uint32) {
	if data, ok := kit.PeerState(id); ok {
		g.peers[id] = tfar.DecodePeerState(data)
	} else {
		delete(g.peers, id)
	}
}

// publish tells the others what the player's radios are doing, and the server
// who can hear whom. Without a position to go by, or on more nets than the
// server takes, the player gets and reaches the whole channel.
func (g *Game) publish(st *gamevoice.State, mine tfar.PeerState, speakRangeScale float64) {
	if err := kit.SetState(mine.Encode()); err != nil {
		kit.Warnf("The radios could not be published: %v", err)
	}
	var route *kit.Route
	if r, ok := gamevoice.RouteFor(st.Self, st.Radios, st.SpeakerRadios, speakRangeScale); ok {
		route = &kit.Route{Pos: r.Pos, Radius: r.Radius, Hears: r.Hears, Speaks: r.Speaks}
	}
	err := ""
	if e := kit.SetRoute(route); e != nil {
		err = e.Error()
	}
	if err != g.routeErr {
		g.routeErr = err
		if err != "" {
			kit.Warnf("The voice route could not be set, so the server sends every voice: %s", err)
		}
	}
}

// tellStrangers says who in the channel matches nobody in the mission. One
// message for all of them: half a lobby may be late.
func tellStrangers(names []string) error {
	slices.Sort(names)
	who := strings.Join(names[:min(len(names), 5)], ", ")
	if more := len(names) - 5; more > 0 {
		who = kit.T("{names} and {n} more", "names", who, "n", more)
	}
	return kit.Alert(kit.T("In this channel, but matching nobody in the mission: {who}. You hear them from everywhere at full volume. A TBDSpeak nickname has to be the player's name in the game.", "who", who))
}
