package health

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/chrony"
)

func status(pulse *chrony.Source, ref string, stratum int) chrony.Status {
	st := chrony.Status{Tracking: chrony.Tracking{RefName: ref, Stratum: stratum, Synced: true}}
	st.Sources = append(st.Sources, chrony.Source{Name: "NMEA", Refclock: true, State: "? not selectable"})
	if pulse != nil {
		st.Sources = append(st.Sources, *pulse)
	}
	st.Sources = append(st.Sources, chrony.Source{Name: "129.6.15.28", State: "- not combined"})
	return st
}

func TestEvaluate(t *testing.T) {
	good := &chrony.Source{Name: "PPS", Selected: true, StdDev: 0.2e-6, Samples: 8}
	cases := []struct {
		name   string
		in     Input
		want   Level
		pulse  bool
		reason string
	}{
		{"locked and quiet", Input{Chrony: status(good, "PPS", 1), Fix: 3}, Green, true, ""},
		{"no fix, pulse holds", Input{Chrony: status(good, "PPS", 1), Fix: 1}, Amber, true, "no 3D fix; the pulse still holds"},
		{"noisy pulse", Input{Chrony: status(&chrony.Source{Name: "PPS", Selected: true, StdDev: 12e-6, Samples: 8}, "PPS", 1), Fix: 3}, Amber, true, "the pulse's standard deviation is 12.0 µs, over 5.0 µs"},
		{"very noisy pulse", Input{Chrony: status(&chrony.Source{Name: "PPS", Selected: true, StdDev: 80e-6, Samples: 8}, "PPS", 1), Fix: 3}, Red, true, "the pulse's standard deviation is 80.0 µs, over 50.0 µs"},
		{"fell back to NIST", Input{Chrony: status(&chrony.Source{Name: "PPS", State: "? not selectable"}, "129.6.15.28", 2), Fix: 3}, Red, false, "the pulse is not selected; chrony is using 129.6.15.28"},
		{"no pulse source", Input{Chrony: status(nil, "129.6.15.28", 2), Fix: 3}, Red, false, "chrony has no PPS source"},
		{"pulse just started", Input{Chrony: status(&chrony.Source{Name: "PPS", Selected: true}, "PPS", 1), Fix: 3}, Amber, true, "the pulse has no statistics yet"},
		{"chrony down", Input{ChronyErr: errors.New("refused"), Fix: 3}, Red, false, "chrony is not answering"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.PulseName = "PPS"
			c.in.GPSConnected, c.in.GPSReportAge = true, time.Second
			r := Evaluate(c.in, Default)
			if r.Level != c.want {
				t.Fatalf("level %s, want %s (%v)", r.Level, c.want, r.Reasons)
			}
			if r.PulseSelected != c.pulse {
				t.Errorf("pulse selected %v, want %v", r.PulseSelected, c.pulse)
			}
			if c.reason == "" && len(r.Reasons) != 0 {
				t.Errorf("reasons %v, want none", r.Reasons)
			}
			if c.reason != "" && (len(r.Reasons) == 0 || r.Reasons[0] != c.reason) {
				t.Errorf("reasons %v, want first %q", r.Reasons, c.reason)
			}
		})
	}
}

func TestUnsynchronisedIsRed(t *testing.T) {
	st := status(&chrony.Source{Name: "PPS", Selected: true, StdDev: 1e-7, Samples: 4}, "PPS", 1)
	st.Tracking.Synced = false
	if r := Evaluate(Input{Chrony: st, Fix: 3, PulseName: "PPS"}, Default); r.Level != Red {
		t.Fatalf("level %s, want red", r.Level)
	}
}

func rate(r float64) *float64 { return &r }

// A loose wire on the pulse's input picks up mains hum; chronyd's filter
// averages it to about zero and keeps the pulse selected. The edge rate is
// what tells.
func TestPulseRate(t *testing.T) {
	for _, c := range []struct {
		rate  *float64
		level Level
		sig   string
	}{
		{nil, Green, SignalUnknown},
		{rate(1.0), Green, SignalOK},
		{rate(0.94), Green, SignalOK},
		{rate(64), Red, SignalNoise},
		{rate(0), Red, SignalNone},
	} {
		good := &chrony.Source{Name: "PPS", Selected: true, StdDev: 0.2e-6, Samples: 8}
		in := Input{Chrony: status(good, "PPS", 1), Fix: 3, PulseName: "PPS", PulseRate: c.rate, GPSConnected: true, GPSReportAge: time.Second}
		r := Evaluate(in, Default)
		if r.Level != c.level || r.PulseSignal != c.sig || !r.PulseSelected {
			t.Errorf("rate %v: %+v", c.rate, r)
		}
	}
}

// The chain from the GPS to chronyd: each link that breaks is red, with the
// link named, even where chronyd still claims the pulse.
func TestChain(t *testing.T) {
	ok := func() Input {
		pulse := &chrony.Source{Name: "PPS", Selected: true, StdDev: 0.2e-6, Samples: 8, LastRx: 10}
		st := status(pulse, "PPS", 1)
		st.Sources[0].Samples, st.Sources[0].LastRx = 8, 5 // NMEA, fed by gpsd
		return Input{Chrony: st, Fix: 3, PulseName: "PPS", NMEAName: "NMEA", PulseRate: rate(1), GPSConnected: true, GPSReportAge: time.Second}
	}
	cases := []struct {
		name   string
		change func(*Input)
		level  Level
		reason string // a reason that must be there
		broken string // the link that must show broken
	}{
		{"all well", func(*Input) {}, Green, "", ""},
		{"gpsd stopped", func(in *Input) { in.GPSConnected = false }, Red, "gpsd is not answering", "gpsd"},
		{"GPS silent", func(in *Input) { in.GPSReportAge = 40 * time.Second }, Red, "gpsd has sent no report for 40 s: is the GPS powered?", "gpsd"},
		{"gpsd stopped feeding chrony", func(in *Input) { in.Chrony.Sources[0].LastRx = 300 }, Red,
			"gpsd is not passing the time to chrony: its last NMEA sample is 300 s old", "gpsd → chrony"},
		{"chrony coasting on a stale pulse", func(in *Input) { in.Chrony.Sources[1].LastRx = 344 }, Red,
			"chrony has taken no pulse sample for 344 s; it is coasting on the last", "chrony's pulse sample"},
		{"chrony stopped", func(in *Input) { in.ChronyErr = errors.New("refused") }, Red, "chrony is not answering", "chrony"},
		{"no pulse, no fix", func(in *Input) { in.PulseRate = rate(0); in.Fix = 1 }, Red, "no 3D fix", "pulse on the wire"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := ok()
			c.change(&in)
			r := Evaluate(in, Default)
			if r.Level != c.level {
				t.Fatalf("level %s, want %s: %v", r.Level, c.level, r.Reasons)
			}
			if c.reason != "" && !contains(r.Reasons, c.reason) {
				t.Errorf("reasons %q lack %q", r.Reasons, c.reason)
			}
			for _, l := range r.Chain {
				if l.Name == c.broken && l.OK {
					t.Errorf("link %s shows well: %+v", l.Name, r.Chain)
				}
				if l.Name != c.broken && !l.OK && c.broken != "pulse on the wire" {
					t.Errorf("link %s shows broken too: %+v", l.Name, r.Chain)
				}
			}
			for _, reason := range r.Reasons {
				if strings.Contains(reason, "still holds") && c.name == "no pulse, no fix" {
					t.Errorf("says the pulse still holds with no pulse: %q", r.Reasons)
				}
			}
		})
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
