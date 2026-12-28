package tfar

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Every table keyed by a string the extension sends stops growing at
// maxEntries; a unit already known is still updated past it. Before, a
// chatty or hostile local extension grew the client's memory for the life
// of the session, bounded only by the 1 MiB frame.
func TestParserMapsBounded(t *testing.T) {
	s := NewSession()
	now := time.Now()
	s.Handle("FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~", now)
	pos := func(name string) string {
		return fmt.Sprintf("POS\t%s\t[0,0,0]\t0\ttrue\t\t\t\t\t0\t1~", name)
	}
	for i := 0; i < maxEntries*2; i++ {
		s.Handle(pos(fmt.Sprintf("unit-%d", i)), now)
	}
	s.mu.Lock()
	units := len(s.units)
	s.mu.Unlock()
	if units > maxEntries {
		t.Fatalf("%d units retained, want at most %d", units, maxEntries)
	}
	// An existing unit still updates.
	s.Handle("POS\tunit-1\t[5,5,5]\t0\ttrue\t\t\t\t\t0\t1~", now)
	s.mu.Lock()
	u := s.units["unit-1"]
	s.mu.Unlock()
	if u == nil || u.pos[0] != 5 {
		t.Fatalf("known unit not updated past the cap: %+v", u)
	}
	// Unknown verbs are remembered up to the cap too.
	for i := 0; i < maxEntries*2; i++ {
		s.Handle(fmt.Sprintf("VERB%d\tx~", i), now)
	}
	s.mu.Lock()
	seen, counts := len(s.unknownSeen), len(s.cmdCounts)
	s.mu.Unlock()
	if seen > maxEntries || counts > maxEntries {
		t.Fatalf("unknownSeen=%d cmdCounts=%d, want at most %d", seen, counts, maxEntries)
	}
}

// countingTracer is a Tracer that can be switched on and off, as the client's
// is from its debug tab.
type countingTracer struct {
	on     bool
	traces int
}

func (c *countingTracer) Tracing() bool          { return c.on }
func (c *countingTracer) Trace(string, []string) { c.traces++ }

// Everything else the parser keys or sizes by a string from the peer is
// bounded too: the SETCFG table, the memory behind first-seen and change dumps,
// the radios in one FREQ and the frequencies on one speaker. The first bounds
// covered units and verbs and missed these, so whoever is on the link could
// grow the client's memory a megabyte a frame.
func TestPeerStringsCannotGrowTheParser(t *testing.T) {
	s := NewSession()
	tr := &countingTracer{}
	s.Tracer = tr
	var dumps []string
	s.Logf = func(format string, args ...any) { dumps = append(dumps, fmt.Sprintf(format, args...)) }
	now := time.Now()
	sizes := func() (config, traceLast, rawLogged int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.config), len(s.traceLast), len(s.rawLogged)
	}

	// SETCFG keeps the keys the client reads and nothing else, however many
	// arrive first, and no value longer than a name needs to be.
	for i := range maxEntries * 2 {
		s.Handle(fmt.Sprintf("SETCFG\tjunk%d\t%s\tSTRING~", i, strings.Repeat("x", 4096)), now)
	}
	s.Handle("SETCFG\tserious_channelName\t"+strings.Repeat("n", 1<<16)+"\tSTRING~", now)
	s.Handle("SETCFG\theadsetLowered\ttrue\tBOOL~", now)
	if config, _, _ := sizes(); config > len(knownConfig) {
		t.Fatalf("%d SETCFG keys kept, want at most the %d that are read", config, len(knownConfig))
	}
	s.mu.Lock()
	name, lowered := s.config["serious_channelName"], s.config["headsetLowered"]
	s.mu.Unlock()
	if len(name) != maxConfigValue || lowered != "true" {
		t.Fatalf("a real key after the junk: channel name of %d bytes (want %d), headsetLowered %q",
			len(name), maxConfigValue, lowered)
	}

	// With the trace off, units arriving leave nothing behind for it.
	pos := func(name string) string {
		return fmt.Sprintf("POS\t%s\t[0,0,0]\t0\ttrue\t\t\t\t\t0\t1~", name)
	}
	for i := range maxEntries * 2 {
		s.Handle(pos(fmt.Sprintf("quiet-%d", i)), now)
	}
	if _, traceLast, _ := sizes(); traceLast != 0 || tr.traces != 0 {
		t.Fatalf("with the trace off: %d keys remembered, %d traces", traceLast, tr.traces)
	}

	// With it on, the memory is capped, and an absurd name is not a key.
	tr.on = true
	for i := range maxEntries * 2 {
		s.Handle(pos(fmt.Sprintf("traced-%d", i)), now)
	}
	s.Handle(pos(strings.Repeat("z", 1<<16)), now)
	if _, traceLast, _ := sizes(); traceLast > maxEntries {
		t.Fatalf("%d trace keys remembered, want at most %d", traceLast, maxEntries)
	}
	// A change is still noticed under a key that is remembered.
	before := tr.traces
	s.Handle("POS\ttraced-1\t[9,9,9]\t0\ttrue\t\t\t\t\t0\t1~", now)
	s.Handle("POS\ttraced-1\t[9,9,9]\t0\ttrue\t\t\t\t\t0\t1~", now)
	if tr.traces != before+1 {
		t.Fatalf("%d traces for one change and one repeat, want 1", tr.traces-before)
	}

	// First-seen dumps: unknown verbs and tangent edges are the peer's
	// strings, and each dump line is cut.
	for i := range maxEntries * 2 {
		s.Handle(fmt.Sprintf("TANGENT\tedge%d\t%s~", i, strings.Repeat("y", 4096)), now)
		s.Handle(fmt.Sprintf("NOVERB%d\t%s~", i, strings.Repeat("y", 4096)), now)
	}
	if _, _, rawLogged := sizes(); rawLogged > maxEntries {
		t.Fatalf("%d first-seen keys remembered, want at most %d", rawLogged, maxEntries)
	}
	for _, d := range dumps {
		if strings.HasPrefix(d, "raw ") && len(d) > maxRawDump+maxTraceKey+64 {
			t.Fatalf("a first-seen dump of %d bytes was logged", len(d))
		}
	}

	// One FREQ cannot carry more radios than a list may hold, nor one
	// speaker more frequencies.
	var many []string
	for i := range maxRadiosPerList * 4 {
		many = append(many, fmt.Sprintf(`"%d.5|1|both|radio%d"`, 30+i, i))
	}
	s.Handle("FREQ\t["+strings.Join(many, ",")+"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~", now)
	s.mu.Lock()
	radios := len(s.radios)
	s.mu.Unlock()
	if radios == 0 || radios > maxRadiosPerList {
		t.Fatalf("%d radios kept from one FREQ, want 1..%d", radios, maxRadiosPerList)
	}
	var freqs []string
	for i := range maxRadiosPerList * 4 {
		freqs = append(freqs, fmt.Sprintf("%d.1", 30+i))
	}
	s.Handle("SPEAKERS\tspk1\n"+strings.Join(freqs, "|")+"\n\n[0,0,0]\n7\nNONE~", now)
	s.mu.Lock()
	speakers := len(s.speakers)
	longest := 0
	for _, sp := range s.speakers {
		longest = max(longest, len(sp.freqs))
	}
	s.mu.Unlock()
	if speakers != 1 || longest > maxRadiosPerList {
		t.Fatalf("%d speakers, the longest with %d frequencies; want 1 with at most %d",
			speakers, longest, maxRadiosPerList)
	}
}
