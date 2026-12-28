package tfar

import (
	"hash/maphash"
	"strings"
)

// Tracer receives raw-command dumps for diagnosing what TFAR actually sends.
//
// The parser reports two kinds of dump through it. A first-seen dump goes to
// Logf (one per verb per session — enough to confirm a field layout against the
// assumed offsets). A change dump goes here, every time a command's fields
// differ from the last one seen under the same key: the verb for FREQ, verb
// plus unit name for POS, so one unit going quiet is not masked by another one
// moving. It is the only way to answer "does this mod move any field at all
// when X happens in-game", which a once-per-verb dump cannot — the question
// came up for ACE unconsciousness and will come up for the next mod too.
//
// It is genuinely noisy (a walking player changes their POS on every frame), so
// the implementation is expected to cap or ring-buffer what it keeps, and a
// Session with no Tracer does no change tracking at all.
type Tracer interface {
	Trace(key string, fields []string)
}

// tracing reports whether tr wants change dumps right now. A Tracer may say so
// with a Tracing method; one that does not is always asked.
//
// The client installs its tracer for the life of the session and turns the
// dumps on from a debug tab, so "is there a Tracer" was always yes, and the
// per-key memory below grew with every unit name a peer sent whether or not
// anybody was looking at a trace.
func tracing(tr Tracer) bool {
	if tr == nil {
		return false
	}
	if t, ok := tr.(interface{ Tracing() bool }); ok {
		return t.Tracing()
	}
	return true
}

const (
	// maxTraceKey is the longest key remembered for first-seen and change
	// dumps. A key is a verb, or a verb and a unit name; one longer than this
	// is not something a dump would help with, and the peer chooses it.
	maxTraceKey = 256
	// maxRawDump is how much of a raw command a first-seen dump shows. Enough
	// for any real field layout; a line can otherwise be the whole megabyte
	// frame, and the client keeps the last couple of hundred.
	maxRawDump = 512
)

// traceSeed keys the hash traceLast stores, per process, so a peer cannot
// build two lines that hash alike.
var traceSeed = maphash.MakeSeed()

// clipDump cuts a dump line to maxRawDump bytes, on a rune boundary.
func clipDump(line string) string {
	if len(line) <= maxRawDump {
		return line
	}
	cut := maxRawDump
	for cut > 0 && line[cut]&0xC0 == 0x80 {
		cut--
	}
	return line[:cut] + "…"
}

// logRawOnce dumps the first raw command seen for a verb (tabs shown as \t) so
// the live TFAR field layout can be confirmed against the assumed offsets.
//
// The table of verbs already dumped is bounded like every other one keyed by
// what the peer sends (roomFor): past the cap, and for a key too long to be a
// verb, nothing is dumped and nothing is remembered.
func (s *Session) logRawOnce(verb string, f []string) {
	if len(verb) > maxTraceKey {
		return
	}
	s.mu.Lock()
	if s.rawLogged == nil {
		s.rawLogged = map[string]bool{}
	}
	if !roomFor(s.rawLogged, verb) {
		s.mu.Unlock()
		return
	}
	seen := s.rawLogged[verb]
	s.rawLogged[verb] = true
	s.mu.Unlock()
	if seen {
		return
	}
	s.logf("raw %s (%d fields): %s", verb, len(f), clipDump(strings.Join(f, `\t`)))
}

// logTraceOnChange hands a command to the Tracer whenever it differs from the
// last one traced under the same key. See Tracer for what the key means.
//
// Nothing is tracked while the Tracer is not tracing. When it is, what is
// remembered per key is a hash of the line rather than the line, the table is
// bounded (roomFor), and a key too long to be a verb and a name is skipped.
func (s *Session) logTraceOnChange(key string, f []string) {
	tr := s.Tracer
	if !tracing(tr) || len(key) > maxTraceKey {
		return
	}
	var h maphash.Hash
	h.SetSeed(traceSeed)
	for _, field := range f {
		h.WriteString(field)
		h.WriteByte('\t')
	}
	sum := h.Sum64()
	s.mu.Lock()
	if s.traceLast == nil {
		s.traceLast = map[string]uint64{}
	}
	if !roomFor(s.traceLast, key) {
		s.mu.Unlock()
		return
	}
	last, seen := s.traceLast[key]
	s.traceLast[key] = sum
	s.mu.Unlock()
	if !seen || last != sum {
		tr.Trace(key, f)
	}
}

// maxRadioDumps caps how many FREQ dumps logRadiosOnChange will write. A player
// riding the frequency dial changes the payload on nearly every 13 Hz tick, and
// the log is a diagnostic aid, not a flight recorder.
const maxRadioDumps = 20

// logRadiosOnChange dumps a FREQ command whenever its radio arrays differ from
// the last one dumped, rather than only the first (logRawOnce, keyed on the verb,
// fires once at mission start).
//
// The difference matters for reading a capture back: the interesting layout
// question — what the 4th `|` token of a radio entry is, and whether two radios
// of the same class carry distinct values there — is usually only answerable
// once the player has retuned a radio *in* the mission, which the once-per-verb
// dump can never show. Everything past the arrays (life state, nickname, the
// terrain tail) is left out of the comparison: it churns constantly and none of
// it is a field whose offset is in doubt.
func (s *Session) logRadiosOnChange(f []string) {
	if len(f) < 3 {
		s.logRawOnce("FREQ", f)
		return
	}
	payload := f[1] + "\x00" + f[2]
	s.mu.Lock()
	if payload == s.lastRadioPayload || s.radioDumps >= maxRadioDumps {
		s.mu.Unlock()
		return
	}
	s.lastRadioPayload = payload
	s.radioDumps++
	last := s.radioDumps == maxRadioDumps
	s.mu.Unlock()
	s.logf("raw FREQ (%d fields): %s", len(f), clipDump(strings.Join(f, `\t`)))
	if last {
		s.logf("raw FREQ: dump limit reached, no further radio changes will be logged")
	}
}
