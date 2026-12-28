package tfar

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

// gameGoneTimeout is how long the session keeps going after the last POS or
// FREQ before treating the mission as over and leaving game mode. TFAR sends
// both every frame while a mission runs, so a gap this long means it is over
// (aborted, disconnected, back to slotting, addon unloaded) even when no
// MISSIONEND arrived. Generous enough to ride out a loading screen; the session
// re-joins by itself once the data resumes.
const gameGoneTimeout = 5 * time.Second

// GameGoneTimeout is gameGoneTimeout, for the driver's own watchdog to agree
// with.
const GameGoneTimeout = gameGoneTimeout

// rejoinLatchMax caps how long the anti-bounce latch can hold us out of game
// mode. Normally the latch lifts as soon as the mission's data stops, but
// waiting *only* for that means a MISSIONEND never followed by a real gap — a
// scripted ending while the world keeps running, or a mission change whose next
// POS lands inside gameGoneTimeout — keeps the client out of the radio channel
// for the whole of the next mission, with nothing to lift it.
//
// It has to be longer than gameGoneTimeout: the mission's last POS keeps
// gameRunning true for that long, so a shorter ceiling would let us rejoin on
// the tail of the mission that just ended and then leave again once it dried
// up, which is the exact bounce the latch exists to stop.
const rejoinLatchMax = gameGoneTimeout + 2*time.Second

// TickInterval is how often a driver should call Tick while a session is live:
// ~13 Hz, the rate TFAR's own plugin re-evaluates at. A tangent edge should
// not wait for it — see Wake.
const TickInterval = 75 * time.Millisecond

// action is what the driver does with the game session on one tick.
type action int

const (
	actPostState action = iota // in a live session: push the game state
	actLeave                   // the mission is over: leave game mode
	actLatch                   // the mission is over and we already left
	actJoin                    // a mission is feeding us: enter game mode
	actWait                    // nothing to do
)

// Action is a Tick's verdict, for the driver.
type Action = action

// The exported names of the five actions.
const (
	ActState Action = actPostState
	ActLeave Action = actLeave
	ActLatch Action = actLatch
	ActJoin  Action = actJoin
	ActWait  Action = actWait
)

func (a action) String() string {
	switch a {
	case actPostState:
		return "state"
	case actLeave:
		return "leave"
	case actLatch:
		return "latch"
	case actJoin:
		return "join"
	default:
		return "wait"
	}
}

// nextAction is the session state machine, kept pure so every transition is
// testable without a driver.
func nextAction(ended, active, running, blocked bool, channel string) action {
	switch {
	case active && (ended || !running):
		return actLeave
	case ended:
		// MISSIONEND with no session to leave: the client's own watchdog
		// dropped game mode first, or the join never succeeded. Latch anyway —
		// the position updates still draining from the mission that just ended
		// must not pull us straight back in, which is the same bounce the latch
		// exists to stop.
		return actLatch
	case active:
		return actPostState
	case !running || blocked || channel == "":
		// Wait for SETCFG to provide the channel, and only join once a mission
		// is genuinely feeding us — TFAR gates POS/FREQ on
		// getClientStateNumber, so they stop in the lobby and slotting screens
		// even though the addon is still loaded.
		return actWait
	default:
		return actJoin
	}
}

// JoinInfo is what a driver needs to enter game mode: the radio channel the
// mission configured, and the gate on moving the player into it.
type JoinInfo struct {
	Channel  string
	Password string
	// AutoMove is TFAR's noAutomoveSpectator gate at the moment of joining, so
	// a mission that starts with us already spectating does not move us in the
	// first place. Restated on every state afterwards (gamevoice.State.AutoMove).
	AutoMove bool
	// SourceName and SourceVersion say which mod is behind the session, for the
	// client's debug view: "TFAR" and "1.0" or the version 0.9.12 stated.
	SourceName    string
	SourceVersion string
}

// Step is one Tick's verdict and the data that goes with it.
type Step struct {
	Action Action
	// Join is set for ActJoin.
	Join JoinInfo
	// State is set for ActState: this tick's full game state.
	State *gamevoice.State
	// Ended says an ActLeave or ActLatch was caused by MISSIONEND rather than
	// by the data drying up — a log line's worth of difference.
	Ended bool
	// Running and Blocked are the two conditions that gate joining, for the
	// debug view: whether a mission is feeding data, and whether the anti-bounce
	// latch is holding.
	Running, Blocked bool
}

// Tick advances the session state machine and says what the driver should do
// now. It is meant to run every TickInterval, and sooner when Wake fires.
//
// The transitions that are the session's own business happen here: leaving a
// session (or latching after a MISSIONEND with no session to leave) resets the
// mission state and arms the rejoin latch. The ones that depend on the driver
// do not — a join only counts once the driver reports it succeeded
// (SetSessionActive), and a posted state's answer comes back through
// SetSpeaking, or SetSessionActive(false) when the client turns out to have left
// game mode on its own.
func (s *Session) Tick(now time.Time) Step {
	s.mu.Lock()
	ended := s.missionEnded
	s.missionEnded = false
	channel := s.config["serious_channelName"]
	password := s.config["serious_channelPassword"]
	autoMove := s.autoMoveLocked()
	active := s.sessionActive
	version := s.addonVersionLocked()
	s.ranTick = now
	s.mu.Unlock()
	running := s.gameRunning(now, gameGoneTimeout)
	if !running {
		// The mission's data has stopped, so nothing we do next can be a
		// bounce off its tail end. Whatever took us out of game mode is
		// settled; the next mission may join freely.
		s.allowRejoin()
	}
	blocked := s.rejoinBlocked(now)

	// Log every change of the two conditions that gate joining, so a session
	// that never enters game mode can be diagnosed from the log.
	s.mu.Lock()
	changed := running != s.prevRunning || blocked != s.prevBlocked
	s.prevRunning, s.prevBlocked = running, blocked
	s.mu.Unlock()
	if changed {
		s.logf("mission data running=%v, rejoin latched=%v", running, blocked)
	}

	step := Step{Ended: ended, Running: running, Blocked: blocked}
	switch step.Action = nextAction(ended, active, running, blocked, channel); step.Action {
	case actLeave:
		s.setSessionActive(false)
		s.resetMission()
		// MISSIONEND lands while position updates are still draining, so
		// hold off rejoining until that data stops — otherwise we bounce
		// straight back into the radio channel and out again seconds later.
		s.blockRejoin(now)
		if ended {
			s.logf("mission ended: leaving game mode")
		} else {
			s.logf("no mission data for %s: leaving game mode", gameGoneTimeout)
		}
	case actLatch:
		s.resetMission()
		s.blockRejoin(now)
		s.logf("mission ended while out of a session: holding off rejoin")
	case actJoin:
		step.Join = JoinInfo{
			Channel: channel, Password: password, AutoMove: autoMove,
			SourceName: "TFAR", SourceVersion: version,
		}
	case actPostState:
		st := s.buildState(now)
		step.State = &st
	}
	return step
}

// SetSessionActive records whether the client is in game mode for this
// session: true after a join the driver got accepted, false when the driver
// learns the client has left on its own, so the next Tick re-joins instead of
// posting into the void for the rest of the mission.
func (s *Session) SetSessionActive(v bool) { s.setSessionActive(v) }

func (s *Session) setSessionActive(v bool) {
	s.mu.Lock()
	s.sessionActive = v
	s.mu.Unlock()
}

// SessionActive reports whether the session believes the client is in game
// mode.
func (s *Session) SessionActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionActive
}

// SetSpeaking records who the client currently hears talking, by in-game name,
// for IS_SPEAKING and the 0.9.12 POS reply.
func (s *Session) SetSpeaking(names []string) { s.setSpeaking(names) }

func (s *Session) setSpeaking(names []string) {
	set := nameSet(names)
	s.mu.Lock()
	s.speaking = set
	s.mu.Unlock()
}

// SetReceiving records who is being heard over one of our radios right now,
// for the receiving digit of IS_SPEAKING.
func (s *Session) SetReceiving(names []string) { s.setReceiving(names) }

func (s *Session) setReceiving(names []string) {
	set := nameSet(names)
	s.mu.Lock()
	s.receiving = set
	s.mu.Unlock()
}

func nameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// ResetMission drops everything tied to the current mission, as Tick does on
// leaving one. A driver calls it when the extension link is lost: the DLL
// replays what it can on reconnect, and stale positions must not outlive the
// mission they came from.
func (s *Session) ResetMission() { s.resetMission() }

// NeedConfig reports whether the session is still waiting for TFAR's config —
// specifically the serious-mode channel, without which it cannot join. It is
// what should make DFRAME answer NEEDCFG, which asks the addon to resend it.
func (s *Session) NeedConfig() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.config["serious_channelName"] == ""
}

// Wake fires when a tangent edge changes the state, so a driver can run Tick
// at once rather than waiting out the rest of the interval: the client opens
// the microphone off this state, and a tick's delay on key-down clips the first
// syllable of every transmission. Buffered 1 and signalled only on an actual
// edge.
func (s *Session) Wake() <-chan struct{} { return s.wake }

// VerbCounts is how many of each verb Arma has sent this session, for the
// debug view.
func (s *Session) VerbCounts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.cmdCounts))
	for v, n := range s.cmdCounts {
		out[v] = n
	}
	return out
}

// cmdSummary renders the per-verb command counts for the log.
func (s *Session) cmdSummary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cmdCounts) == 0 {
		return "(none received — Arma is not calling the extension or is gated)"
	}
	parts := make([]string, 0, len(s.cmdCounts))
	for v, n := range s.cmdCounts {
		parts = append(parts, fmt.Sprintf("%s=%d", v, n))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

// Summary is a one-line account of the session for the log and the debug
// view: what Arma has sent, the channel it named, and whether a mission is
// feeding data.
func (s *Session) Summary(now time.Time) string {
	s.mu.Lock()
	channel := s.config["serious_channelName"]
	active := s.sessionActive
	s.mu.Unlock()
	return fmt.Sprintf("commands so far: %s | channel=%q sessionActive=%v running=%v "+
		"(last game data %s ago) rejoinBlocked=%v",
		s.cmdSummary(), channel, active, s.gameRunning(now, gameGoneTimeout),
		s.GameDataAge(now), s.rejoinBlocked(now))
}
