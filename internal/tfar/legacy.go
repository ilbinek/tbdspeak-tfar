package tfar

// TFAR 0.9.12 support.
//
// The 0.9.12 addon (Workshop item 620019431) and the 1.0 line (894678801) both
// call `"task_force_radio_pipe" callExtension` and both keep the DLL at their
// addon folder's root, so one build serves both and nothing about installing it
// changes. What differs is the shape of the messages, and this file holds every
// place the two dialects part company:
//
//   - POS carries the position as three bare floats rather than one `[x,y,z]`
//     token, has no object interception, no spectator flag and no enemy flag,
//     and must be *answered* with SPEAKING/NOT_SPEAKING or the addon paints a
//     red hint over the screen (fn_sendPlayerInfo.sqf:28).
//   - FREQ carries the diver radio's frequency and volume that 1.0 dropped,
//     which pushes the whole tail two fields along.
//   - The serious-mode channel arrives as a VERSION hello instead of SETCFG.
//   - IS_SPEAKING is answered with a word rather than two digits.
//   - There is no SETCFG, DFRAME, MISSIONEND or radio tower, and the settings
//     that only exist in 1.0 simply keep their defaults.
//
// The authority for all of it is 0.9.12's own TeamSpeak plugin — the parser at
// ts/src/plugin.cpp:1769, processGameCommand — rather than the SQF, which says
// what is sent but not how any of it was ever read.
//
// One thing is worth knowing before reading the position code: 0.9.12 reports
// every unit *relative to the local player's eyes*, with the player themselves
// pinned at [0,0,0] (fn_preparePositionCoordinates.sqf). That needs no
// conversion. Everything downstream — reach, terrain, panning — only ever asks
// for distances and bearings between two of these points, and they are all in
// the same frame, which is exactly why upstream centres its listener on the
// origin (plugin.cpp:1618). The one place it breaks is death: the addon skips
// the subtraction `if (alive TFAR_currentUnit)`, so a dead player sees everyone
// else in absolute world coordinates and therefore kilometres away. See
// selfUnpositionedLocked.

import (
	"strings"
	"time"
)

// dialect is which TFAR is on the other end of the extension.
type dialect int

const (
	dialectUnknown dialect = iota
	dialectModern          // the TFAR 1.0 line
	dialectLegacy          // TFAR 0.9.12
)

func (d dialect) String() string {
	switch d {
	case dialectModern:
		return "modern"
	case dialectLegacy:
		return "legacy"
	default:
		return "unknown"
	}
}

// Dialect names which TFAR the session has decided it is hearing: "modern"
// (the 1.0 line), "legacy" (0.9.12), or "unknown" before anything settled it.
func (s *Session) Dialect() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dialect.String()
}

// AddonVersion is the addon version 0.9.12 states in its VERSION hello, and
// "1.0" for the 1.0 line, which never states one; "" before the dialect is
// known.
func (s *Session) AddonVersion() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addonVersionLocked()
}

func (s *Session) addonVersionLocked() string {
	if s.dialect == dialectModern {
		// 1.0 never states its own version, so name the line instead of
		// leaving the client with nothing to show.
		return "1.0"
	}
	return s.addonVersion
}

// sniffDialect reads one command for evidence of which TFAR sent it, and
// returns dialectUnknown when it carries none.
//
// Pure, and deliberately so: which command settles it depends on what the
// mission does first, so the whole table is worth having under test rather than
// discovered a mission at a time.
func sniffDialect(raw string, f []string) dialect {
	// The async marker settles it on its own and covers most traffic: 1.0
	// appends it to every fire-and-forget call, and 0.9.12 — whose every call
	// blocks on a named pipe transaction — has no such thing.
	if strings.HasSuffix(raw, "~") {
		return dialectModern
	}
	if len(f) == 0 {
		return dialectUnknown
	}
	switch f[0] {
	case "VERSION":
		// 0.9.12's hello, carrying the addon version and the serious-mode
		// channel. 1.0 has no such verb; it only *queries* ours, as
		// `TS_INFO<TAB>VERSION`.
		if len(f) == 4 {
			return dialectLegacy
		}
	case "SETCFG", "DFRAME", "MISSIONEND", "RadioTwrAdd", "RadioTwrDel", "IS_SPEAKING_BULK":
		return dialectModern // none of these exist in 0.9.12
	case "TANGENT_DD":
		return dialectLegacy // 1.0 dropped the diver radio's tangent
	case "FREQ":
		// The diver radio's frequency and volume are what 1.0 removed, so the
		// field count alone tells the two apart.
		switch len(f) {
		case 14:
			return dialectLegacy
		case 11:
			return dialectModern
		}
	case "POS":
		// Both send 14 fields. Only 1.0 sends the position as a single
		// `[x,y,z]` token; 0.9.12 spreads it over three bare floats.
		if len(f) >= 3 {
			if strings.HasPrefix(strings.TrimSpace(f[2]), "[") {
				return dialectModern
			}
			return dialectLegacy
		}
	case "TANGENT", "TANGENT_LR":
		// 1.0 appends the radio's classname; 0.9.12 stops at the subtype. A
		// short one proves nothing — the tail is optional in both — so only the
		// long form is evidence.
		if len(f) >= 6 {
			return dialectModern
		}
	case "TRACK":
		// Both send analytics. 0.9.12 packs the whole piwik query into one
		// field; 1.0 sends three and marks the call async, so 1.0's never
		// reaches this far.
		if len(f) == 2 {
			return dialectLegacy
		}
	}
	return dialectUnknown
}

// noteDialect latches which TFAR we are talking to, the first time a command
// gives it away, logs the decision once, and returns what stands now.
//
// Latched rather than re-derived because one Arma process loads one TFAR: the
// addon cannot change under us, and a single odd message must not be able to
// flip the whole parser mid-mission.
func (s *Session) noteDialect(raw string, f []string) dialect {
	s.mu.Lock()
	if s.dialect != dialectUnknown {
		d := s.dialect
		s.mu.Unlock()
		return d
	}
	d := sniffDialect(raw, f)
	if d == dialectUnknown {
		s.mu.Unlock()
		return dialectUnknown
	}
	s.dialect = d
	s.mu.Unlock()
	s.logf("dialect=%s (settled by %s)", d, f[0])
	return d
}

// legacyMode reports whether TFAR 0.9.12 is on the other end.
//
// Unknown counts as modern, which is what keeps an unrecognised future TFAR on
// today's code path rather than on the older one.
func (s *Session) legacyMode() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dialect == dialectLegacy
}

// POS<TAB>name<TAB>x<TAB>y<TAB>z<TAB>viewAngle<TAB>canSpeak<TAB>useSW<TAB>useLR
//
//	<TAB>useDD<TAB>vehicle<TAB>terrainInt<TAB>voiceVolume<TAB>ownDirection
//
// Fourteen fields, read exactly as plugin.cpp:1803 reads them.
//
// Two of them are headings and neither is the obvious one. Field 5 is the
// *reported* unit's view angle, which the addon fills in only for the local
// player and leaves at 0 for everyone else — so a remote unit has no facing at
// all, and loses nothing but the voice-cone boost, exactly as it lost it
// upstream. That 0 must not be read as a heading: it is due north, and would
// boost the unit for every listener north of them (selfOnlyDir). Field 13 is the local player's own heading, restated on every POS
// whoever it is about; upstream refreshes its own view angle from it on each one
// (plugin.cpp:1657), and so do we, because POS is round-robined across players
// and waiting for our own to come round again would make turning your head lag.
func (s *Session) handlePOSLegacy(f []string, now time.Time) {
	s.logRawOnce("POS", f)
	// Keyed per unit, and traced ahead of the length guard, for the reason
	// handlePOS gives: a POS too short to act on is what the trace is for.
	if len(f) > 1 {
		s.logTraceOnChange("POS/"+f[1], f)
	}
	if len(f) < 14 {
		return
	}
	// Absent or unparseable falls back to unity; an explicit 0 does not. See
	// unit.voiceVolume for why 0 has to be a value here rather than "missing".
	vv := defaultVoiceVolume
	if v, ok := parseFinite(f[12]); ok && v >= 0 {
		vv = v
	}
	s.applyPOS(posFields{
		name:        f[1],
		pos:         vec3{atofField(f, 2), atofField(f, 3), atofField(f, 4)},
		dir:         parseHeading(f[5]),
		selfOnlyDir: true,
		canSpeak:    isTrue(f[6]),
		useSW:       isTrue(f[7]),
		useLR:       isTrue(f[8]),
		useDD:       isTrue(f[9]),
		// 0.9.12 puts neither TFAR_forceSpectator nor a side check on the wire,
		// so spectator and enemy stay false and the spectator rules — which only
		// ever bind while the mission has flagged us — simply never fire.
		vehicle:     f[10],
		terrainInt:  atoiField(f, 11),
		voiceVolume: vv,
		selfDir:     parseHeading(f[13]),
		hasSelfDir:  true,
	}, now)
}

// FREQ<TAB>sw<TAB>lr<TAB>dd<TAB>alive<TAB>speakDist<TAB>ddVolume<TAB>nickname
//
//	<TAB>waves<TAB>terrainCoef<TAB>globalVolume<TAB>voiceVolume
//	<TAB>recvDistMult<TAB>speakerDistance
//
// Fourteen fields against 1.0's eleven: the diver radio's frequency (3) and
// volume (6) are what 1.0 removed, and they push everything after them along.
// Field 11, voiceVolume, is restated here and read from POS instead — there it
// rides every position update rather than waiting out fn_sendFrequencyInfo's
// half second, and upstream ignores it here too (plugin.cpp:1877 reads every
// token in this message except that one).
func (s *Session) handleFREQLegacy(f []string, now time.Time) {
	s.logRadiosOnChange(f)
	s.logTraceOnChange("FREQ", f)
	if len(f) < 8 {
		return
	}
	speak, _ := parseFinite(f[5])
	radios := append(parseRadios(f[1], "sw"), parseRadios(f[2], "lr")...)
	// 0.9.12 lists the diver radio on its own (field 3); 1.0 folds it into
	// the short-wave list and re-routes it under water.
	radios = append(radios, parseRadios(f[3], "dd")...)
	s.applyFREQ(freqFields{
		radios:    radios,
		alive:     f[4] == "true",
		speakDist: speak,
		nick:      f[7],
		waves:     wavesField(f, 8),
		tail:      readFreqTail(f, legacyFreqTail),
	}, now)
}

// VERSION<TAB>addonVersion<TAB>channelName<TAB>channelPassword
//
// 0.9.12's hello, and the only place it ever names the serious-mode channel —
// there is no SETCFG. Writing the two channel keys into the same config map
// SETCFG fills is what lets the auto-join in bridge.go work unchanged.
//
// Deliberately not noteGameData, and upstream excludes VERSION from its own "in
// game" test for the same reason (plugin.cpp:2056). The addon sends it once per
// player-update cycle regardless of whether a mission is running, so counting it
// as game data would pin the client in the radio channel for as long as Arma is
// open.
func (s *Session) handleVersion(f []string) {
	if len(f) < 4 {
		return
	}
	s.mu.Lock()
	// One VERSION is one complete player-update pass — see deadUnitsLocked.
	s.sweep++
	changed := s.addonVersion != f[1] || s.config["serious_channelName"] != f[2]
	s.addonVersion = f[1]
	s.config["serious_channelName"] = f[2]
	s.config["serious_channelPassword"] = f[3]
	s.mu.Unlock()
	if changed {
		s.logf("VERSION addon=%s channel=%q", f[1], f[2])
	}
}

// deadUnitsLocked marks the units 0.9.12 has stopped reporting as dead.
//
// That addon never reports a corpse: fn_getNearPlayers.sqf filters on
// `isPlayer && alive && !tf_forceSpectator`, and the far list is built from
// allUnits, which excludes the dead. Nor does it tell us — fn_sendPlayerKilled
// writes two fields and 0.9.12's own plugin tests `tokens.size() > 2`
// (plugin.cpp:1775), so upstream's KILLED handler is unreachable dead code and
// the message never arrives. Absence is the whole death signal.
//
// So the unit is kept and flagged rather than deleted, which is what the rest of
// the model needs: a dead player still in the payload is silenced by
// gamevoice.directReach's "the living never hear spectators", while one that has
// simply vanished falls through to the client's unity default and comes back
// *louder* than when they were alive. That was the bug this exists to fix.
//
// **Sweeps, not seconds.** The far list is walked round-robin, so how long a
// living player can legitimately go unreported scales with the roster: a clock
// short enough to be responsive for two players would silence half a
// forty-player mission. fn_processPlayerPositions.sqf:75 sends VERSION exactly
// when both lists have been fully processed and are about to be rebuilt, which
// is the tick upstream counts as currentDataFrame (plugin.cpp:1795), and the
// rule below is hasClientData's (plugin.cpp:584): stale when missed by more than
// one pass. It costs nothing to be right at any roster size.
//
// No clock backstop is needed either. VERSION and POS come from the same branch
// of the same per-frame handler, so the counter cannot stall while positions
// still flow, and when both stop it is the mission ending — gameGoneTimeout's
// business, not this one's.
//
// Nothing is ever deleted here. A unit stays for the mission (resetMission
// clears the table) because deleting it is precisely the failure being avoided,
// and a player who really did leave stops matching anyway: their own client
// leaves game mode and restores their nickname, which is what the match is on.
//
// s.mu must be held.
func (s *Session) deadUnitsLocked() {
	for name, u := range s.units {
		if name == s.selfNick || u.killed || s.sweep-u.lastSweep <= 1 {
			continue
		}
		u.killed = true
		u.canSpeak = false
		s.logf("%s: no position for %d passes — dead", name, s.sweep-u.lastSweep)
	}
}

// selfAliveLocked reports whether the local player is alive.
//
// FREQ's flag is the only aliveness 0.9.12 states, and on that dialect it has to
// be taken at its word. The reading buildState uses for 1.0 — that canSpeak
// proves a respawn before FREQ catches up — rests on 1.0 computing canSpeak as
// `(...) && (alive unit || isSpectating)`. 0.9.12's fn_canSpeak.sqf is only eye
// depth and vehicle isolation: it means "head above water" and says nothing at
// all about being alive, so borrowing it there leaves a dead player reported
// alive for the rest of the mission. Nothing is lost by dropping it — 0.9.12
// sends FREQ every half second (fn_sendFrequencyInfo.sqf), so a respawn lands
// promptly regardless.
//
// s.mu must be held.
func (s *Session) selfAliveLocked(u *unit) bool {
	if s.dialect == dialectLegacy {
		return u.alive() && s.alive
	}
	return u.alive() && (s.alive || u.canSpeak)
}

// posReply answers a legacy POS about the unit named in it.
//
// The addon treats anything other than these three words as a plugin error and
// paints it over the screen for ten seconds (fn_sendPlayerInfo.sqf:28), so
// answering is not optional. It also drives lip sync, which is what the two real
// answers are for; a unit we have never been told about gets the neutral OK
// rather than a claim that they are silent.
func (s *Session) posReply(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.units[name]; !known {
		return "OK"
	}
	if s.speaking[name] {
		return "SPEAKING"
	}
	return "NOT_SPEAKING"
}

// speakingReply answers a legacy IS_SPEAKING.
//
// The same two words, but a unit we do not track answers NOT_SPEAKING rather
// than posReply's neutral OK: this is a question, not a status line, and
// upstream answers it the same way for a nickname it cannot resolve
// (plugin.cpp:1925). The caller compares against "SPEAKING" either way
// (fn_isSpeaking.sqf:21), so this is about saying what we mean.
func (s *Session) speakingReply(name string) string {
	if r := s.posReply(name); r == "SPEAKING" {
		return r
	}
	return "NOT_SPEAKING"
}

// selfUnpositionedLocked reports that the local player's coordinate frame cannot
// be trusted, so the client should place everyone in-head rather than cull them
// by a distance that means nothing.
//
// It is 0.9.12's dead-player bug: fn_preparePositionCoordinates.sqf subtracts
// the local eye position only `if (alive TFAR_currentUnit)`, while still
// reporting the local player at [0,0,0]. The moment you die, everyone else's
// coordinates flip to absolute world space and land tens of kilometres from that
// origin, so upstream's spectators hear next to nobody. Rather than reproduce
// that, the client is told to skip the geometry for as long as it lasts — the
// same treatment gamevoice.Spatialize already gives two spectators.
//
// s.mu must be held.
func (s *Session) selfUnpositionedLocked() bool {
	return s.dialect == dialectLegacy && !s.alive
}

// atofField is atoiField for a number that is not whole: 0 for a field that is
// absent or unreadable. TFAR's own parse is equally forgiving
// (parseArmaNumberToInt), and a coordinate it cannot state is the origin.
func atofField(f []string, i int) float64 {
	v, _ := floatField(f, i)
	return v
}
