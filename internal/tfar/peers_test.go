package tfar

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ilbinek/tbdspeak-tfar/internal/gamevoice"
)

func TestAPlayersStateArrivesAsItWasSent(t *testing.T) {
	radios := []gamevoice.Radio{
		{Frequency: "52.1", PTT: true, Range: 5000, Kind: "sw", Class: "tf_anprc152"},
		{Frequency: "40", Range: 20000, Kind: "lr"},
		{Frequency: "52.1", PTT: true, Range: 20000, Kind: "lr", Class: "tf_rt1523g"},
		{PTT: true},
		{Frequency: "61", PTT: true},
	}
	sent := PeerStateOf(radios, 60)
	want := PeerState{SpeakDistance: 60, Sending: []Sending{{"52.1", 20000, "lr", "tf_rt1523g"}, {Frequency: "61"}}}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("the state is %+v", sent)
	}
	if got := DecodePeerState(sent.Encode()); !reflect.DeepEqual(got, want) {
		t.Errorf("what arrives is %+v", got)
	}
	var p gamevoice.Player
	ranges := want.Tell(&p)
	if p.SpeakDistance != 60 || p.TxKinds["52.1"] != "lr" || p.TxModels["52.1"] != "tf_rt1523g" || ranges["52.1"] != 20000 || len(p.TxFrequencies) != 2 {
		t.Errorf("the player became %+v with %v", p, ranges)
	}
	if _, named := p.TxKinds["61"]; named {
		t.Error("a kind nobody gave was made up")
	}
}

func TestAnEmptyStateIsNoBytes(t *testing.T) {
	if b := PeerStateOf([]gamevoice.Radio{{Frequency: "52"}}, 0).Encode(); len(b) != 0 {
		t.Errorf("%q", b)
	}
}

// Anybody can send one, and what the game reports is not always a number.
func TestAHostileStateIsHarmless(t *testing.T) {
	var many []string
	for i := range 500 {
		many = append(many, fmt.Sprintf(`{"f":"%d"}`, i))
	}
	for _, s := range []string{
		"", "null", "7", "[]", "{", "\x00\xff", `{"tx":{}}`, `{"speak":"x"}`, `{"speak":1e999}`,
		`{"speak":-5,"tx":[{"f":"52","r":-1e300},{"f":""},null]}`,
		`{"tx":[` + strings.Join(many, ",") + `]}`,
		`{"tx":[{"f":"` + strings.Repeat("ř", 1000) + `","k":"` + strings.Repeat("k", 1000) + `"}]}`,
	} {
		p := DecodePeerState([]byte(s))
		if len(p.Sending) > maxSending || p.SpeakDistance < 0 {
			t.Errorf("%.40q became %+v", s, p)
		}
		for _, tx := range p.Sending {
			if tx.Range < 0 || tx.Frequency == "" || utf8.RuneCountInString(tx.Frequency) > maxStateString || utf8.RuneCountInString(tx.Kind) > maxStateString {
				t.Errorf("%.40q became %+v", s, tx)
			}
		}
	}
	bad := PeerStateOf([]gamevoice.Radio{{Frequency: "1", PTT: true, Range: math.Inf(1)}, {Frequency: "2", PTT: true, Range: math.NaN()}}, math.NaN())
	if got := DecodePeerState(bad.Encode()); got.SpeakDistance != 0 || len(got.Sending) != 2 || got.Sending[0].Range != 0 || got.Sending[1].Range != 0 {
		t.Errorf("what is no number arrives as %+v", got)
	}
}

func TestTheLargestStateFitsTheServersLimit(t *testing.T) {
	var radios []gamevoice.Radio
	long := strings.Repeat("🎙", 200)
	for i := range 100 {
		radios = append(radios, gamevoice.Radio{Frequency: fmt.Sprint(i, long), PTT: true, Range: 12345.678901234567, Kind: long, Class: long})
	}
	b := PeerStateOf(radios, 1.0/3).Encode()
	if len(b) > maxState {
		t.Errorf("%d bytes, and the server takes %d", len(b), maxState)
	}
	if n := len(DecodePeerState(b).Sending); n < 3 {
		t.Errorf("only %d of the radios are in it", n)
	}
}
