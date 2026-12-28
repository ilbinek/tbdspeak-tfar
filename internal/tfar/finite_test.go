package tfar

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

// Numbers from the extension link must never reach gamevoice as NaN or ±Inf.
// The reception model is written for ordinary numbers, and a NaN range that got
// through would crash the client outright. strconv.ParseFloat accepts "NaN"
// and "Inf" with a nil error, which is why every read goes through parseFinite.

func TestParseFiniteRefusesNonFinite(t *testing.T) {
	for _, s := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity", "1e400", "-1e400", "", "x"} {
		if v, ok := parseFinite(s); ok {
			t.Errorf("parseFinite(%q) = %v, true; want it refused", s, v)
		}
	}
	if v, ok := parseFinite(" 12.5 "); !ok || v != 12.5 {
		t.Errorf("parseFinite(%q) = %v, %v; want 12.5, true", " 12.5 ", v, ok)
	}
}

// TestNonFiniteFieldsNeverReachGameState feeds a non-finite value through each
// numeric field the parser reads, then searches the whole built state for one.
// Searching the state rather than the one field means a value that leaks out
// somewhere unexpected is caught as well.
func TestNonFiniteFieldsNeverReachGameState(t *testing.T) {
	const (
		modernFREQ = "FREQ\t[\"52.1|1|both|r0\"]\t[\"No_LR_Radio\"]\ttrue\t40\tSentry\twaves\t7\t1\t1\t20~"
		// POS<TAB>name<TAB>pos<TAB>dir<TAB>canSpeak<TAB><TAB><TAB><TAB>vehicle<TAB>terrain<TAB>voiceVolume
		modernPOS = "POS\tBob\t%s\t%s\ttrue\t\t\t\t%s\t0\t%s"
	)
	legacyField := func(line string, i int, v string) string {
		f := strings.Split(line, "\t")
		f[i] = v
		return strings.Join(f, "\t")
	}
	for _, bad := range []string{"NaN", "+Inf", "-Inf", "1e400"} {
		cases := map[string][]string{
			"FREQ speak distance": {"FREQ\t[]\t[]\ttrue\t" + bad + "\tMe"},
			"FREQ radio volume":   {"FREQ\t[\"52.1|" + bad + "|0|rifle\"]\t[]\ttrue\t20\tMe"},
			"TANGENT range":       {modernFREQ, "TANGENT\tPRESSED\t52.1\t" + bad + "\tdigital\tradio_0~"},
			"POS position":        {modernFREQ, fmt.Sprintf(modernPOS, "["+bad+",0,0]", "0", noVehicle, "1")},
			"POS heading":         {modernFREQ, fmt.Sprintf(modernPOS, "[0,0,0]", bad, noVehicle, "1")},
			"POS voice volume":    {modernFREQ, fmt.Sprintf(modernPOS, "[0,0,0]", "0", noVehicle, bad)},
			"POS vehicle isolation": {modernFREQ, fmt.Sprintf(modernPOS, "[0,0,0]", "0",
				"veh1"+vehicleFieldSep+bad+vehicleFieldSep+"0", "1")},
			"tower range":           {"RadioTwrAdd\ttwr1;" + bad + ";[0,0,0]"},
			"tower position":        {"RadioTwrAdd\ttwr1;5000;[" + bad + ",0,0]"},
			"speaker volume":        {"SPEAKERS\tspk1\n52.1\n\n[0,0,0]\n" + bad + "\nNONE"},
			"intercom volume":       {"SETCFG\tintercomVolume\t" + bad + "\tSCALAR~"},
			"intercom ducking":      {"SETCFG\tintercomDucking\t" + bad + "\tSCALAR~"},
			"interception strength": {"SETCFG\tobjectInterceptionStrength\t" + bad + "\tSCALAR~"},
			"legacy speak distance": {legacyField(legacyFREQ, 5, bad)},
			"legacy voice volume":   {legacyFREQ, legacySelfPOS, legacyField(legacyRemotePOS, 12, bad)},
			"legacy position":       {legacyFREQ, legacySelfPOS, legacyField(legacyRemotePOS, 2, bad)},
		}
		for name, lines := range cases {
			s := NewSession()
			for _, l := range lines {
				s.dispatch(l)
			}
			if path := nonFinite(reflect.ValueOf(s.buildStateNow()), "State"); path != "" {
				t.Errorf("%s = %s: %s reached the game state", name, bad, path)
			}
		}
	}
}

// nonFinite returns the path of the first NaN or ±Inf anywhere inside v, or "".
func nonFinite(v reflect.Value, path string) string {
	switch v.Kind() {
	case reflect.Float32, reflect.Float64:
		if f := v.Float(); math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprintf("%s (%v)", path, f)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return nonFinite(v.Elem(), path)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if p := nonFinite(v.Field(i), path+"."+v.Type().Field(i).Name); p != "" {
				return p
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if p := nonFinite(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if p := nonFinite(it.Value(), fmt.Sprintf("%s[%v]", path, it.Key())); p != "" {
				return p
			}
		}
	}
	return ""
}
