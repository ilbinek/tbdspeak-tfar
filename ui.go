package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ilbinek/tbdspeak-plugin-kit/abi"
	"github.com/ilbinek/tbdspeak-plugin-kit/kit"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamekit"
	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// What the player sees of the plugin: a line in the main window, the settings
// page and the debug view. The first question is always whether Arma gets
// through to TBDSpeak, so that is what the line and the page begin with, and
// they say so when the extension in some folder looks for it at another port.

// listener is the name of the one in plugin.json.
const listener = "arma"

func (g *game) showUI() {
	kit.Status(g.statusLine)
	kit.SettingsPage(g.settingsPage)
	kit.Window(g.debugView)
	kit.OnListen(kit.Redraw)
	kit.OnFolders(kit.Redraw)
	kit.OnServer(kit.Redraw)
	kit.Every(500*time.Millisecond, func(time.Time) { kit.Redraw() })
}

// port is where TBDSpeak listens for Arma, 0 while it does not, and why.
func port() (n int, err string) {
	l, ok := kit.Listener(listener)
	if !ok || l.Err != "" {
		return 0, l.Err
	}
	return l.Port, ""
}

// lost is the folders whose extension is the plugin's but looks for TBDSpeak
// at another port than it listens on.
func lost() []kit.GameFolder {
	at, _ := port()
	var out []kit.GameFolder
	for _, f := range kit.Folders().Folders {
		if at != 0 && f.State == abi.FolderInstalled && f.Port != 0 && f.Port != at {
			out = append(out, f)
		}
	}
	return out
}

func (g *game) statusLine() (text, level string) {
	at, err := port()
	switch {
	case g.Playing:
		return kit.T("In a mission, players: {n}", "n", g.Players), kit.OK
	case g.link.conn != nil:
		if g.joinErr != "" {
			return kit.T("Cannot join the mission"), kit.Warn
		}
		return kit.T("Arma is connected"), kit.OK
	case err != "":
		return kit.T("The port for Arma is taken"), kit.Bad
	case at == 0:
		return kit.T("Arma is not connected"), ""
	}
	if l := lost(); len(l) > 0 {
		return kit.T("Arma uses port {other}, not {port}", "other", l[0].Port, "port", at), kit.Warn
	}
	return kit.T("Arma is not connected"), ""
}

// ---- the settings page ----

func (g *game) settingsPage() []kit.Node {
	return []kit.Node{g.reached(), voices(), radioSounds(), extension(), portSetting()}
}

func (g *game) reached() kit.Node {
	at, err := port()
	n := kit.Group(kit.T("Connection to Arma"))
	add := func(x ...kit.Node) { n.Children = append(n.Children, x...) }
	if g.link.conn != nil {
		add(kit.Badge(kit.T("Arma 3"), kit.T("Connected"), kit.OK),
			kit.KeyValue(kit.T("Extension"), g.link.version))
		if v := g.addon(); v != "" {
			add(kit.KeyValue(kit.T("TFAR"), v))
		}
	} else {
		add(kit.Badge(kit.T("Arma 3"), kit.T("Not connected"), kit.Warn))
	}
	switch {
	case err != "":
		p := kit.KeyValue(kit.T("Port"), kit.T("TBDSpeak cannot listen: another program may be using the port. {why}", "why", err))
		p.Level = kit.Bad
		add(p)
	case at != 0:
		add(kit.KeyValue(kit.T("Port"), kit.T("TBDSpeak listens on {port}", "port", at)))
	}
	for _, f := range lost() {
		add(kit.Colored(kit.T("The extension in this folder looks for TBDSpeak on port {other}, but it listens on {port}, so Arma cannot connect:\n{dir}", "other", f.Port, "port", at, "dir", f.Path), kit.Warn),
			change("port:"+f.ID, kit.T("Set it to {port}", "port", at), kit.Primary, func() error { return kit.ConfigureFiles(f.ID) }))
	}
	switch {
	case g.Playing:
		add(kit.KeyValue(kit.T("Mission"), kit.T("In the channel {channel}, players: {n}", "channel", g.ChannelName(), "n", g.Players)))
	case g.link.conn != nil && g.joinErr != "":
		p := kit.KeyValue(kit.T("Mission"), kit.T("Cannot be joined: {why}", "why", g.joinWhy))
		p.Level = kit.Warn
		add(p)
	case g.link.conn != nil:
		add(kit.KeyValue(kit.T("Mission"), kit.T("None is running")))
	case err == "" && len(lost()) == 0:
		add(kit.Text(kit.T("Arma connects by itself once it runs with TFAR and the extension below is installed.")))
	}
	return n
}

// addon is which TFAR the mission runs, "" until it is known.
func (g *game) addon() string {
	if g.tfar.Dialect() == "unknown" {
		return ""
	}
	return g.tfar.AddonVersion()
}

func voices() kit.Node {
	return kit.Group(kit.T("Voices"),
		kit.Bind("directional", kit.Switch("", kit.T("Directional audio (place voices by in-game direction)"), true, nil)),
		kit.Bind("radioKey", kit.Switch("", kit.T("In-game radio key opens your microphone"), true, nil)),
		kit.Bind("hearSelf", kit.Switch("", kit.T("Hear yourself through your other radios"), true, nil)),
	)
}

func radioSounds() kit.Node {
	n := kit.Group(kit.T("Radio sounds"),
		kit.Bind("soundPack", kit.Choice("", kit.T("Sounds"), "", []kit.Option{
			{ID: "", Label: kit.T("TBDSpeak (synthesized)")},
			{ID: "tfar", Label: kit.T("TFAR")},
			{ID: "tfar-new", Label: kit.T("TFAR, new set")},
			{ID: "tfar-old", Label: kit.T("TFAR, old set")},
		}, nil)))
	loading := false
	if kit.Setting("soundPackLoading", &loading); loading {
		n.Children = append(n.Children, kit.Waiting(kit.T("Downloading the sounds…")))
	}
	n.Children[0].Note = kit.T("The TFAR sounds are the original recordings by the Task Force Arrowhead Radio team, used with their permission. They are downloaded from TFAR's GitHub repository when you choose them.")
	return n
}

func portSetting() kit.Node {
	p := kit.Number("", kit.T("Extension port"), 9877, 1, 65535, 1, nil)
	p.Note = kit.T("Where Arma's extension finds TBDSpeak. Changing it changes the folders above too; restart Arma afterwards.")
	return kit.Group(kit.T("Port"), kit.Bind("linkPort", p))
}

// change is a button that does something to a folder. TBDSpeak says how it
// goes; what can go wrong here is only that it was pressed too late.
func change(id, label, style string, do func() error) kit.Node {
	b := kit.Button(id, label, func() {
		if err := do(); err != nil {
			kit.Warnf("The folder was not changed: %v", err)
		}
	})
	b.Style, b.Disabled = style, kit.Folders().Busy
	return b
}

func extension() kit.Node {
	all := kit.Folders()
	n := kit.Group(kit.T("The extension in Arma"),
		kit.Text(kit.T("TBDSpeak replaces TFAR's extension DLL with its own, which talks to this client instead of TeamSpeak. TFAR's addon itself is not touched, and the original DLL is kept so you can switch back. Close Arma 3 first.")))
	add := func(x ...kit.Node) { n.Children = append(n.Children, x...) }
	for _, f := range all.Folders {
		title := f.Name
		if title == "" {
			title = kit.T("Folder")
		}
		status := kit.Text(f.Status)
		switch f.State {
		case abi.FolderInstalled:
			status.Level = kit.OK
		case abi.FolderForeign:
			status.Level = kit.Warn
		}
		path := kit.Text(f.Path)
		path.Mono = true
		install := change("install:"+f.ID, installLabel(f), "", func() error { return kit.InstallFiles(f.ID) })
		if f.State != abi.FolderInstalled || f.Outdated {
			install.Style = kit.Primary
		}
		install.Disabled = !f.CanInstall
		restore := change("restore:"+f.ID, kit.T("Restore original"), "", func() error { return kit.RestoreFiles(f.ID) })
		restore.Disabled = !f.CanRestore
		folder := kit.Group(title, path, status)
		if f.Outdated {
			folder.Children = append(folder.Children, kit.Colored(kit.T("A newer version of the extension is out."), kit.Warn))
		}
		if f.State == abi.FolderInstalled && f.Port != 0 {
			folder.Children = append(folder.Children, kit.KeyValue(kit.T("Looks for TBDSpeak on"), strconv.Itoa(f.Port)))
		}
		folder.Children = append(folder.Children, kit.Row(install, restore,
			change("forget:"+f.ID, kit.T("Forget"), "", func() error { return kit.ForgetFolder(f.ID) })))
		add(folder)
	}
	switch {
	case all.Searching:
		add(kit.Waiting(kit.T("Searching for your TFAR install…")))
	case len(all.Folders) == 0:
		add(kit.Text(kit.T("No TFAR was found on this computer. If it is installed, choose its folder yourself: the one that contains task_force_radio_pipe_x64.dll.")))
	}
	if all.Message != "" {
		add(kit.Colored(all.Message, all.Level))
	}
	add(kit.Row(
		change("browse", kit.T("Choose a folder…"), "", kit.BrowseFolder),
		change("rescan", kit.T("Search again"), "", kit.ScanFolders)))
	return n
}

func installLabel(f kit.GameFolder) string {
	switch {
	case f.Outdated:
		return kit.T("Update")
	case f.State == abi.FolderInstalled:
		return kit.T("Install again")
	}
	return kit.T("Install")
}

// ---- the debug view ----

// maxTrace is how many of the last strings from Arma are kept while tracing.
const maxTrace = 60

// debug is what is counted and kept for the debug view.
type debug struct {
	async, requests, replayed, unknown int
	last, longest, total               time.Duration // of the answers

	tracing bool
	trace   []string

	// players is who was in the mission at the last step, the player first,
	// kept only while the window is open.
	players []gamekit.Seen
	self    gamevoice.Self
}

// look keeps what a step has seen.
func (d *debug) look(g *game, st *gamevoice.State) {
	d.players, d.self = nil, st.Self
	if !kit.WindowShown() {
		return
	}
	me := st.Self
	d.players = append(d.players, gamekit.Seen{ID: kit.Server().Self, Radios: radioLabels(st.Radios), Player: gamevoice.Player{
		Nickname: me.Nickname, Pos: me.Pos, Dir: me.Dir, IsAlive: me.IsAlive, CanSpeak: me.CanSpeak, Vehicle: me.Vehicle,
	}})
	d.players = append(d.players, g.Seen...)
}

// radioLabels is one entry for each of the player's radios, "sw 67 L*": its
// kind, frequency and ear, and a star while it is keyed. By radio and not by
// frequency, because of two on one net the question is which of them sends.
func radioLabels(radios []gamevoice.Radio) []string {
	var out []string
	for _, r := range radios {
		if r.Frequency == "" {
			continue
		}
		label := r.Frequency
		if r.Kind != "" {
			label = r.Kind + " " + label
		}
		switch r.Stereo {
		case "left":
			label += " L"
		case "right":
			label += " R"
		}
		if r.PTT {
			label += "*"
		}
		out = append(out, label)
	}
	return out
}

func (d *debug) answered(took time.Duration) {
	took = max(took, 0)
	d.requests++
	d.last = took
	d.total += took
	d.longest = max(d.longest, took)
}

// note keeps a string from Arma, and what it was answered.
func (d *debug) note(at time.Time, kind, text, answer string) {
	if !d.tracing {
		return
	}
	line := at.Format("15:04:05.000") + " " + kind + " " + text
	if answer != "" {
		line += " -> " + answer
	}
	line = strings.ReplaceAll(line, "\t", `\t`)
	if len(line) > 240 {
		line = strings.ToValidUTF8(line[:240], "") + "…"
	}
	if len(d.trace) >= maxTrace {
		d.trace = slices.Delete(d.trace, 0, 1)
	}
	d.trace = append(d.trace, line)
}

func (g *game) debugView() []kit.Node {
	text, level := g.statusLine()
	d := &g.debug
	state := kit.Group("", kit.Badge(kit.T("State"), text, level))
	add := func(x ...kit.Node) { state.Children = append(state.Children, x...) }
	if g.link.conn != nil {
		add(kit.KeyValue(kit.T("Extension"), g.link.version), kit.KeyValue(kit.T("TFAR"), g.addon()))
	}
	add(kit.KeyValue(kit.T("From Arma"), kit.T("{async} messages, {asked} questions, {again} sent again, {odd} not understood",
		"async", d.async, "asked", d.requests, "again", d.replayed, "odd", d.unknown)))
	if d.requests > 0 {
		add(kit.KeyValue(kit.T("Answered in"), kit.T("{last} ms, {mean} ms on average, {longest} ms at most",
			"last", ms(d.last), "mean", ms(d.total/time.Duration(d.requests)), "longest", ms(d.longest))))
	}
	if g.Playing {
		if g.Shut {
			add(kit.Colored(kit.T("Your microphone is shut while you spectate."), kit.Warn))
		}
		if g.Hearing < 1 {
			add(kit.Colored(kit.T("The game has your hearing at {percent} %.", "percent", math.Round(g.Hearing*100)), kit.Warn))
		}
		switch {
		case d.self.Unpositioned:
			add(kit.Text(kit.T("TFAR gives no positions while you spectate.")))
		case d.self.RelativePositions:
			add(kit.Text(kit.T("Positions are relative to you, so yours is always 0.")))
		}
	}

	table := kit.Table([]string{
		kit.T("Name"), kit.T("Status"), kit.T("Position"), kit.T("Heading"), kit.T("Distance"), kit.T("Loudness"), kit.T("Matched"),
		kit.T("Talking"), kit.T("Frequencies"), kit.T("Reach"), kit.T("Vehicle"), kit.T("Blocked"),
	}, nil, kit.T("Nobody: no mission is running."))
	if g.Playing {
		for _, p := range d.players {
			table.Rows = append(table.Rows, d.row(p, p.Nickname == d.self.Nickname))
			if len(table.Rows) == 250 {
				break
			}
		}
	}

	raw := kit.Group(kit.T("What Arma sends"),
		kit.Switch("trace", kit.T("Show the last messages"), d.tracing, func(on bool) { d.tracing, d.trace = on, nil }))
	raw.Children[0].Note = kit.T("They contain the names and positions of the players. They are only shown here.")
	if d.tracing {
		t := kit.Text(strings.Join(d.trace[max(0, len(d.trace)-16):], "\n"))
		if t.Mono = true; len(d.trace) == 0 {
			t.Text = kit.T("Nothing yet.")
		}
		raw.Children = append(raw.Children, t)
	}
	file := kit.Bind("traceFile", kit.Switch("", kit.T("Write everything into a file, for a bug report"), false, nil))
	var path string
	kit.Setting("tracePath", &path)
	file.Note = kit.T("It contains the names and positions of the players, so look at who you give it to. It ends when you switch it off or TBDSpeak is closed, and the next one replaces it:\n{file}", "file", path)
	raw.Children = append(raw.Children, file)
	return []kit.Node{state, table, raw}
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 2, 64)
}

func (d *debug) row(p gamekit.Seen, self bool) []kit.Cell {
	cells := make([]kit.Cell, 12)
	set := func(i int, text, level string) { cells[i] = kit.Cell{Text: text, Level: level} }
	meters := func(m float64) string { return kit.T("{n} m", "n", strconv.FormatFloat(m, 'f', 0, 64)) }
	set(0, p.Nickname, "")
	set(1, kit.T("alive"), kit.OK)
	switch {
	case !p.IsAlive:
		set(1, kit.T("dead"), kit.Bad)
	case p.CanSpeak != nil && !*p.CanSpeak:
		set(1, kit.T("silenced"), kit.Warn)
	case p.VoiceVolume != nil && *p.VoiceVolume == 0:
		set(1, kit.T("muted"), kit.Warn)
	}
	set(2, fmt.Sprintf("%.2f, %.2f, %.2f", p.Pos[0], p.Pos[1], p.Pos[2]), "")
	deg := math.Mod(math.Atan2(p.Dir[0], p.Dir[1])*180/math.Pi+360, 360)
	set(3, fmt.Sprintf("%.0f°", deg), "")
	if self {
		set(4, kit.T("you"), "")
	} else {
		set(4, meters(math.Hypot(math.Hypot(p.Pos[0]-d.self.Pos[0], p.Pos[1]-d.self.Pos[1]), p.Pos[2]-d.self.Pos[2])), "")
		set(5, strconv.FormatFloat(p.Gain, 'f', 2, 64), "")
		if p.ID != 0 {
			set(6, kit.T("yes"), "")
		} else {
			set(6, kit.T("no"), kit.Warn)
		}
		if p.SpeakDistance > 0 {
			set(9, meters(p.SpeakDistance), "")
		}
	}
	if p.ID != 0 && kit.Talking(p.ID) {
		set(7, kit.T("yes"), kit.OK)
	}
	set(8, strings.Join(p.Radios, ", "), "")
	if v := p.Vehicle; v != nil && v.ID != "" && v.ID != "no" {
		slot := "-"
		if v.IntercomSlot != nil && *v.IntercomSlot >= 0 {
			slot = strconv.Itoa(*v.IntercomSlot)
		}
		set(10, v.ID+"/"+slot, map[bool]string{true: kit.OK}[p.Intercom])
	}
	switch {
	case p.TerrainInterception > 0:
		set(11, kit.T("terrain, {n} m", "n", strconv.FormatFloat(p.TerrainInterception, 'f', 0, 64)), "")
	case p.ObjectInterception > 0:
		set(11, kit.T("objects: {n}", "n", p.ObjectInterception), "")
	}
	return cells
}
