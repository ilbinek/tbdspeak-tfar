package tfar

import (
	"strings"
	"testing"
	"time"
)

// Real 0.9.12 messages, in the shape fn_preparePositionCoordinates.sqf and
// fn_sendFrequencyInfo.sqf build them and the shape plugin.cpp:1803/1877 read
// them. Kept as whole strings rather than assembled from parts, because a field
// map is exactly the kind of thing a helper can get consistently wrong in both
// the code and the test.
const (
	// Sentry at the origin (0.9.12 always reports the local player there),
	// facing 90°, alive, SW and LR usable, no vehicle, clear line of sight,
	// full voice, own heading 90.
	legacySelfPOS = "POS\tSentry\t0\t0\t0\t90\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t90"
	// Alpha 10 m east of Sentry — relative, as 0.9.12 reports everyone but the
	// local player. Their own view angle is the 0 the addon always sends for a
	// remote unit; the trailing 90 is Sentry's heading restated.
	legacyRemotePOS = "POS\tAlpha\t10\t0\t0\t0\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t90"
	// One SW radio, no LR, no diver radio, alive, 20 m speak range, diver volume
	// 9, nickname, waves, terrain coefficient 7, global volume 1, voice volume 1,
	// receiving multiplier 1, speaker distance 20.
	legacyFREQ = "FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\tNo_DD_Radio\ttrue\t20\t9" +
		"\tSentry\t0.3\t7\t1\t1\t1\t20"
	legacyVERSION = "VERSION\t0.9.12\tTaskForceRadio\tsecret"
)

func TestSniffDialect(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want dialect
	}{
		{"legacy POS", legacySelfPOS, dialectLegacy},
		{"legacy FREQ", legacyFREQ, dialectLegacy},
		{"legacy VERSION", legacyVERSION, dialectLegacy},
		{"legacy tangent", "TANGENT\tPRESSED\t52.1\t3000\tdigital", dialectUnknown},
		{"legacy diver tangent", "TANGENT_DD\tPRESSED\t60\t0\tdd", dialectLegacy},
		{"legacy track", "TRACK\tpiwik.php?idsite=2&rec=1", dialectLegacy},

		{"modern POS", "POS\tSentry\t[0,0,0]\t90\ttrue\ttrue\tfalse\ttrue\tno\t0\t1\t0\t0\t0~",
			dialectModern},
		{"modern FREQ", "FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry" +
			"\twaves\t7\t1\t1\t20", dialectModern},
		{"modern SETCFG", "SETCFG\tserious_channelName\tTaskForceRadio\tSTRING~", dialectModern},
		{"modern DFRAME", "DFRAME~", dialectModern},
		{"modern tangent with classname",
			"TANGENT\tPRESSED\t52.1\t3000\tdigital\ttf_anprc152", dialectModern},
		// The async marker alone settles it, whatever the verb.
		{"async marker", "SPEAKERS\t~", dialectModern},

		{"nothing to go on", "TS_INFO\tPING", dialectUnknown},
		{"empty", "", dialectUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := strings.Split(strings.TrimSuffix(tc.cmd, "~"), "\t")
			if got := sniffDialect(tc.cmd, f); got != tc.want {
				t.Fatalf("sniffDialect(%q) = %v, want %v", tc.cmd, got, tc.want)
			}
		})
	}
}

// TestDialectLatches pins that the first command to give the answer decides it
// for good. One Arma process loads one TFAR, so a later message that happens to
// look like the other version must not flip the whole parser mid-mission.
func TestDialectLatches(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION)
	if !s.legacyMode() {
		t.Fatal("VERSION should have settled the dialect as legacy")
	}
	s.dispatch("DFRAME~")
	if !s.legacyMode() {
		t.Fatal("dialect flipped after it was latched")
	}
}

// TestUnknownDialectStaysModern pins the default. An unrecognised future TFAR
// must land on today's code path rather than on the older one.
func TestUnknownDialectStaysModern(t *testing.T) {
	s := NewSession()
	s.dispatch("TS_INFO\tPING")
	if s.legacyMode() {
		t.Fatal("an unrecognised command should not select the legacy dialect")
	}
}

// TestLegacyAndModernAgree is the regression that matters: the same scene,
// expressed in each dialect, has to reach the client as the same payload.
//
// The two POS layouts share no field offsets past the unit name, and the FREQ
// tails are two fields apart, so a mistake in either map shows up here rather
// than in a mission.
func TestLegacyAndModernAgree(t *testing.T) {
	legacy := NewSession()
	legacy.dispatch(legacyFREQ)
	legacy.dispatch(legacySelfPOS)
	legacy.dispatch(legacyRemotePOS)

	modern := NewSession()
	modern.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tSentry" +
		"\t0.3\t7\t1\t1\t20~")
	modern.dispatch("POS\tSentry\t[0,0,0]\t90\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t0\tfalse\tfalse~")
	modern.dispatch("POS\tAlpha\t[10,0,0]\t0\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t0\tfalse\tfalse~")

	l, m := legacy.buildStateNow(), modern.buildStateNow()
	if l.Self.Nickname != m.Self.Nickname || l.Self.Pos != m.Self.Pos ||
		l.Self.Dir != m.Self.Dir || l.Self.SpeakDistance != m.Self.SpeakDistance ||
		l.Self.IsAlive != m.Self.IsAlive {
		t.Fatalf("self differs:\nlegacy %+v\nmodern %+v", l.Self, m.Self)
	}
	if len(l.Players) != 1 || len(m.Players) != 1 {
		t.Fatalf("players: legacy %d, modern %d", len(l.Players), len(m.Players))
	}
	if l.Players[0].Nickname != m.Players[0].Nickname || l.Players[0].Pos != m.Players[0].Pos {
		t.Fatalf("player differs:\nlegacy %+v\nmodern %+v", l.Players[0], m.Players[0])
	}
	if len(l.Radios) != 1 || len(m.Radios) != 1 || l.Radios[0].Frequency != m.Radios[0].Frequency {
		t.Fatalf("radios differ:\nlegacy %+v\nmodern %+v", l.Radios, m.Radios)
	}
	if *l.Propagation != *m.Propagation {
		t.Fatalf("propagation differs:\nlegacy %+v\nmodern %+v", *l.Propagation, *m.Propagation)
	}
}

// TestLegacyFREQTailOffsets pins the two fields 1.0 dropped. Reading the tail at
// 1.0's offsets would take the diver radio's volume for the terrain coefficient
// and silently change every radio's effective range.
func TestLegacyFREQTailOffsets(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terrainCoef != 7 {
		t.Errorf("terrain coefficient = %v, want 7", s.terrainCoef)
	}
	if s.hearingVolume != 1 {
		t.Errorf("hearing volume = %v, want 1", s.hearingVolume)
	}
	if s.recvDistMult != 1 {
		t.Errorf("receiving distance multiplier = %v, want 1", s.recvDistMult)
	}
	if s.speakerDist != 20 {
		t.Errorf("speaker distance = %v, want 20", s.speakerDist)
	}
	if s.speakDist != 20 {
		t.Errorf("speak distance = %v, want 20", s.speakDist)
	}
}

// TestLegacySelfHeadingRidesEveryPOS pins the field nobody expects to be a
// heading. 0.9.12 restates the local player's own direction on every POS, about
// whoever it is, and reports 0 for a remote unit's own view angle — so turning
// your head has to be picked up from somebody else's message.
func TestLegacySelfHeadingRidesEveryPOS(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ) // establishes selfNick
	s.dispatch(legacySelfPOS)
	// Only Alpha's position is sent, but the tail says Sentry is now facing 180.
	s.dispatch("POS\tAlpha\t10\t0\t0\t0\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t180")

	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.units["Sentry"].dir; got != 180 {
		t.Fatalf("self heading = %v, want 180 (restated on Alpha's POS)", got)
	}
	if got := s.units["Alpha"].dir; got != 0 {
		t.Fatalf("remote heading = %v, want 0 — 0.9.12 never reports one", got)
	}
}

// TestLegacyRemoteHasNoFacingAndNoConeBoost pins what the placeholder 0 in a
// remote unit's view-angle field turns into. Taken as a heading it is due
// north, and every listener north of the speaker got the voice cone's 1.8×
// inner boost; it has to reach the client as no facing at all, while our own
// heading, which 0.9.12 does report, still does.
func TestLegacyRemoteHasNoFacingAndNoConeBoost(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)
	// Alpha 10 m south of Sentry, so Sentry stands due north of them.
	s.dispatch("POS	Alpha	0	-10	0	0	true	true	true	false	no	0	1	90")

	gs := s.buildStateNow()
	if len(gs.Players) != 1 || gs.Players[0].Nickname != "Alpha" {
		t.Fatalf("players = %+v, want just Alpha", gs.Players)
	}
	if got := gs.Players[0].Dir; got != (vec3{}) {
		t.Fatalf("remote facing = %v, want none — 0.9.12 never reports one", got)
	}
	if got := gs.Self.Dir; got == (vec3{}) {
		t.Fatal("own facing lost: 0.9.12 does report the local player's heading")
	}
}

// TestLegacyVERSIONCarriesTheChannel pins 0.9.12's only route to the
// serious-mode channel. There is no SETCFG, so without this the client is never
// asked to join anything and the whole mission is silent.
func TestLegacyVERSIONCarriesTheChannel(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION)
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.config["serious_channelName"]; got != "TaskForceRadio" {
		t.Errorf("channel = %q, want %q", got, "TaskForceRadio")
	}
	if got := s.config["serious_channelPassword"]; got != "secret" {
		t.Errorf("password = %q, want %q", got, "secret")
	}
	if s.addonVersion != "0.9.12" {
		t.Errorf("addon version = %q, want %q", s.addonVersion, "0.9.12")
	}
}

// TestLegacyVERSIONIsNotGameData pins that the hello alone does not make a
// mission look live. 0.9.12 sends it once per player-update cycle whether or not
// one is running, so counting it would keep the client in the radio channel for
// as long as Arma is open (plugin.cpp:2056 excludes it for the same reason).
func TestLegacyVERSIONIsNotGameData(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION)
	if s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("VERSION alone should not count as a running mission")
	}
	s.dispatch(legacySelfPOS)
	if !s.gameRunning(time.Now(), gameGoneTimeout) {
		t.Fatal("POS should count as a running mission")
	}
}

// TestLegacyPOSReply pins the answer 0.9.12 reads back. Anything outside these
// three words becomes a red hint painted over the player's screen for ten
// seconds (fn_sendPlayerInfo.sqf:28), and the two real answers drive lip sync.
func TestLegacyPOSReply(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)

	if got := s.dispatch(legacyRemotePOS); got != "NOT_SPEAKING" {
		t.Fatalf("silent unit: reply = %q, want NOT_SPEAKING", got)
	}
	s.mu.Lock()
	s.speaking = map[string]bool{"Alpha": true}
	s.mu.Unlock()
	if got := s.dispatch(legacyRemotePOS); got != "SPEAKING" {
		t.Fatalf("talking unit: reply = %q, want SPEAKING", got)
	}
	// A unit we have never been told about gets the neutral answer rather than a
	// claim that they are silent.
	if got := s.posReply("Nobody"); got != "OK" {
		t.Fatalf("unknown unit: reply = %q, want OK", got)
	}
}

// TestLegacyIsSpeakingReply pins the other half of the same difference: 0.9.12
// compares the answer to a word (fn_isSpeaking.sqf:21) where 1.0 splits two
// digits per unit.
func TestLegacyIsSpeakingReply(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION) // settle the dialect without any position data
	s.dispatch(legacyFREQ)
	s.dispatch(legacyRemotePOS)
	s.mu.Lock()
	s.speaking = map[string]bool{"Alpha": true}
	s.mu.Unlock()

	if got := s.dispatch("IS_SPEAKING\tAlpha"); got != "SPEAKING" {
		t.Fatalf("IS_SPEAKING = %q, want SPEAKING", got)
	}
	modern := NewSession()
	modern.dispatch("DFRAME~")
	modern.mu.Lock()
	modern.speaking = map[string]bool{"Alpha": true}
	modern.mu.Unlock()
	if got := modern.dispatch("IS_SPEAKING\tAlpha"); got != "10" {
		t.Fatalf("modern IS_SPEAKING = %q, want 10", got)
	}
}

// TestLegacySpeakersUnchanged pins that the one message the two versions agree
// on is left alone. 0.9.12's records are byte-identical to 1.0's, down to the
// empty position that means "wherever the owner is standing".
func TestLegacySpeakersUnchanged(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)
	// SPEAKERS<TAB><VT>id<LF>freq<LF>owner<LF>[]<LF>volume<LF>vehicle<LF>ownerZ,
	// exactly as fn_preparePositionCoordinates.sqf builds a carried radio: the
	// payload opens with the separator, so the first record is empty.
	s.dispatch("SPEAKERS\t\x0btf_anprc152\n52.1\nSentry\n[]\n7\nno\n12")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.speakers) != 1 {
		t.Fatalf("speakers = %+v, want one record", s.speakers)
	}
	for _, sp := range s.speakers {
		if sp.owner != "Sentry" || sp.hasPos || sp.kind != "sw" {
			t.Fatalf("speaker = %+v", sp)
		}
	}
}

// TestLegacyUnpositionedWhileDead pins the one thing 0.9.12 gets wrong that we
// do not pass on. Its addon stops rebasing other players onto the local player's
// eyes the moment they die, so their coordinates flip to absolute world space
// and everyone lands kilometres away; the flag tells the client to stop culling
// by a distance that means nothing.
func TestLegacyUnpositionedWhileDead(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)
	if s.buildStateNow().Self.Unpositioned {
		t.Fatal("a living 0.9.12 player has a perfectly good frame")
	}

	dead := strings.Replace(legacyFREQ, "\ttrue\t20\t9", "\tfalse\t20\t9", 1)
	s.dispatch(dead)
	if !s.buildStateNow().Self.Unpositioned {
		t.Fatal("a dead 0.9.12 player's frame is unusable and must be flagged")
	}

	// 1.0 reports absolute positions throughout, so it is never flagged.
	modern := NewSession()
	modern.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\tfalse\t20\tSentry" +
		"\t0.3\t7\t1\t1\t20~")
	if modern.buildStateNow().Self.Unpositioned {
		t.Fatal("1.0 positions stay usable while dead")
	}
}

// TestTSInfoServer pins the query 0.9.12 makes that 1.0 does not act on, so the
// player can see which server their radio is on.
func TestTSInfoServer(t *testing.T) {
	s := NewSession()
	s.SetAnswers(fakeAnswers{server: "A Server"})
	if got := s.dispatch("TS_INFO\tSERVER"); got != "A Server" {
		t.Fatalf("TS_INFO SERVER = %q, want %q", got, "A Server")
	}
}

// TestLegacyPositionsAreFlaggedRelative pins the label the client's debug tab
// needs. Nothing routes on it — every rule is a distance or a bearing between
// two points in one frame, so the frame's origin cancels — but a Position column
// reading 0, 0, 0 for yourself all mission is the most alarming way a working
// session can look broken, and only the extension knows why it does that.
func TestLegacyPositionsAreFlaggedRelative(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)
	gs := s.buildStateNow()
	if !gs.Self.RelativePositions {
		t.Fatal("0.9.12 reports every unit relative to the local player")
	}
	if gs.Self.Pos != (vec3{0, 0, 0}) {
		t.Fatalf("self = %v, want the origin — 0.9.12 always reports it there", gs.Self.Pos)
	}

	modern := NewSession()
	modern.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tSentry" +
		"\t0.3\t7\t1\t1\t20~")
	if modern.buildStateNow().Self.RelativePositions {
		t.Fatal("1.0 reports absolute positions")
	}
}

// findPlayer picks one player out of a built payload, so the death tests can
// assert on a unit rather than on an index that shifts with map iteration.
func findPlayer(gs gameState, name string) (playerData, bool) {
	for _, p := range gs.Players {
		if p.Nickname == name {
			return p, true
		}
	}
	return playerData{}, false
}

// pass plays one of 0.9.12's player-update passes: VERSION opens it — the addon
// rebuilds both lists and sends it before any position
// (fn_processPlayerPositions.sqf:75) — and a POS follows for each unit still
// being reported. Omitting a name is how a unit dies.
func pass(s *Session, alpha bool) {
	s.dispatch(legacyVERSION)
	s.dispatch(legacySelfPOS)
	if alpha {
		s.dispatch(legacyRemotePOS)
	}
}

// TestLegacyVanishedUnitGoesDead is the regression this whole file's death
// handling exists for. 0.9.12 reports no corpses and sends no usable KILLED, so
// a player who dies simply stops being mentioned — and a unit that is *dropped*
// falls through to the client's unity default and comes back louder than they
// were alive. They have to stay in the payload, flagged dead.
func TestLegacyVanishedUnitGoesDead(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)

	for range 2 {
		pass(s, true)
	}
	if p, ok := findPlayer(s.buildStateNow(), "Alpha"); !ok || !p.IsAlive {
		t.Fatalf("Alpha should be alive while reported: %+v (present=%v)", p, ok)
	}

	// Alpha dies: the addon stops mentioning them. One missed pass is not yet
	// proof — upstream tolerates exactly one (plugin.cpp:584).
	pass(s, false)
	if p, _ := findPlayer(s.buildStateNow(), "Alpha"); !p.IsAlive {
		t.Fatal("one missed pass must not be treated as a death")
	}

	// A second missed pass settles it.
	pass(s, false)
	p, ok := findPlayer(s.buildStateNow(), "Alpha")
	if !ok {
		t.Fatal("a dead player must stay in the payload, or the client hears them at unity")
	}
	if p.IsAlive {
		t.Fatal("Alpha stopped being reported for two passes and is dead")
	}
	if p.CanSpeak != nil && *p.CanSpeak {
		t.Fatal("a dead player produces no direct speech")
	}
}

// TestLegacyRespawnLiftsTheLatch pins the way back. 0.9.12 reports nobody but
// living non-spectators, so a POS arriving at all is the proof of life — reading
// canSpeak for it instead (1.0's rule) would strand a diver who respawned
// underwater, latched dead for the rest of the mission.
func TestLegacyRespawnLiftsTheLatch(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	pass(s, true)
	for range 3 {
		pass(s, false)
	}
	if p, _ := findPlayer(s.buildStateNow(), "Alpha"); p.IsAlive {
		t.Fatal("Alpha should be dead before the respawn")
	}

	// Underwater on respawn: canSpeak false, which on 0.9.12 means only that
	// their head is under, not that they are dead.
	drowned := "POS\tAlpha\t10\t0\t0\t0\tfalse\ttrue\ttrue\tfalse\tno\t0\t1\t90"
	s.dispatch(drowned)
	if p, _ := findPlayer(s.buildStateNow(), "Alpha"); !p.IsAlive {
		t.Fatal("any POS is proof of life on 0.9.12, whatever canSpeak says")
	}
}

// TestLegacyDeathIsCountedInPassesNotSeconds pins the property that makes this
// safe on a full server. The far list is walked round-robin, so how long a
// living player can legitimately go unreported scales with the roster: a clock
// tuned for two players would silence half a forty-player mission. Nothing here
// may depend on unitExpiry.
func TestLegacyDeathIsCountedInPassesNotSeconds(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	pass(s, true)

	// A pass long enough to have blown any wall clock, with Alpha reported once
	// in it — which is exactly what a big roster looks like.
	s.mu.Lock()
	s.units["Alpha"].lastSeen = time.Now().Add(-10 * unitExpiry)
	s.mu.Unlock()
	pass(s, true)

	if p, ok := findPlayer(s.buildStateNow(), "Alpha"); !ok || !p.IsAlive {
		t.Fatalf("a slow pass must not read as a death: %+v (present=%v)", p, ok)
	}
}

// TestModernStillExpires pins that none of this reached 1.0. That addon keeps
// reporting the dead as spectators, so a unit going quiet there means the player
// left — and dropping them is right.
func TestModernStillExpires(t *testing.T) {
	s := NewSession()
	s.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t20\tSentry" +
		"\t0.3\t7\t1\t1\t20~")
	s.dispatch("POS\tAlpha\t[10,0,0]\t0\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t0\tfalse\tfalse~")
	s.mu.Lock()
	s.units["Alpha"].lastSeen = time.Now().Add(-2 * unitExpiry)
	s.mu.Unlock()
	if _, ok := findPlayer(s.buildStateNow(), "Alpha"); ok {
		t.Fatal("1.0 should still drop a unit it has stopped hearing about")
	}
}

// TestLegacySelfDiesOnFREQ pins the other half of the report: the local player
// stayed "alive" after death because buildState reads canSpeak as proof of a
// respawn. That is a 1.0 property — there canSpeak folds in `alive unit ||
// isSpectating`. 0.9.12's fn_canSpeak.sqf is eye depth and vehicle isolation
// only, so on that dialect FREQ's flag is the whole story.
func TestLegacySelfDiesOnFREQ(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS) // canSpeak true: head above water
	if !s.buildStateNow().Self.IsAlive {
		t.Fatal("should start alive")
	}

	dead := strings.Replace(legacyFREQ, "\ttrue\t20\t9", "\tfalse\t20\t9", 1)
	s.dispatch(dead)
	if s.buildStateNow().Self.IsAlive {
		t.Fatal("FREQ said dead; canSpeak means only 'head above water' on 0.9.12")
	}

	// 1.0 keeps the backstop, which is what lets a respawn land before its
	// slower FREQ catches up.
	modern := NewSession()
	modern.dispatch("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\tfalse\t20\tSentry" +
		"\t0.3\t7\t1\t1\t20~")
	modern.dispatch("POS\tSentry\t[0,0,0]\t0\ttrue\ttrue\ttrue\tfalse\tno\t0\t1\t0\tfalse\tfalse~")
	if !modern.buildStateNow().Self.IsAlive {
		t.Fatal("on 1.0 canSpeak still proves a respawn ahead of FREQ")
	}
}

// TestLegacyDeadAreNotMoved pins the gate on the dialect that needs it most.
// 0.9.12 has no SETCFG and therefore no noAutomoveSpectator to switch on, and no
// spectator flag on the wire either — so before this rule existed, every dead
// player on that branch was pulled into the radio channel and held there, in a
// channel where they can hear nobody but other dead players.
func TestLegacyDeadAreNotMoved(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION)
	s.dispatch(legacyFREQ)
	s.dispatch(legacySelfPOS)
	if gs := s.buildStateNow(); gs.AutoMove == nil || !*gs.AutoMove {
		t.Fatalf("a living player belongs in the radio channel, got %v", gs.AutoMove)
	}

	// FREQ is the only aliveness 0.9.12 states for the local player.
	dead := strings.Replace(legacyFREQ, "\ttrue\t20\t9", "\tfalse\t20\t9", 1)
	s.dispatch(dead)
	if gs := s.buildStateNow(); gs.AutoMove == nil || *gs.AutoMove {
		t.Fatalf("a dead player must not be moved or held, got %v", gs.AutoMove)
	}

	s.dispatch(legacyFREQ) // respawn
	if gs := s.buildStateNow(); gs.AutoMove == nil || !*gs.AutoMove {
		t.Fatalf("a respawn must reopen the move, got %v", gs.AutoMove)
	}
}

// TestLegacyAutoMoveBeforeOurOwnPOS covers the window at mission start. The gate
// has nothing to judge until we know who and where we are, and refusing there
// would mean never joining the radio channel at all.
func TestLegacyAutoMoveBeforeOurOwnPOS(t *testing.T) {
	s := NewSession()
	s.dispatch(legacyVERSION)
	s.mu.Lock()
	got := s.autoMoveLocked()
	s.mu.Unlock()
	if !got {
		t.Fatal("the move must be allowed before our own state is known")
	}
}
