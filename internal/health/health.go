// Package health decides green, amber or red from one reading, with the fixed
// thresholds from the stratum 1's phase 1 results (ADR-0059 §8).
package health

import (
	"fmt"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/chrony"
	"github.com/deevnet/deevnet-ntp-appliance/internal/gpsd"
)

// Level is the console's colour.
type Level string

const (
	Green Level = "green"
	Amber Level = "amber"
	Red   Level = "red"
)

// rank orders levels from best to worst.
func (l Level) rank() int {
	switch l {
	case Green:
		return 0
	case Amber:
		return 1
	default:
		return 2
	}
}

// Thresholds are the limits on the pulse's standard deviation, in seconds.
type Thresholds struct {
	// At or under Good the pulse is green; up to Poor it is amber; past
	// Poor it is red.
	Good float64
	Poor float64
}

// Default is v1's built-in thresholds: green under 5 µs, amber from 5 to
// 50 µs. ADR-0059 leaves past 50 µs unnamed; it is red here, because a pulse
// that noisy is no better than time over the internet.
var Default = Thresholds{Good: 5e-6, Poor: 50e-6}

// Input is one reading of chronyd and gpsd.
type Input struct {
	Chrony    chrony.Status
	ChronyErr error
	// The fix mode, already aged (gpsd.State.FixMode).
	Fix int
	// The name chronyd gives the pulse's reference clock.
	PulseName string
	// Edges a second on the pulse's input, from the kernel's counter; nil
	// when not measured (the first reading, or no counter).
	PulseRate *float64
	// gpsd: whether the console is connected to it, and how long since its
	// last report (negative if none yet).
	GPSConnected bool
	GPSReportAge time.Duration
	// The name chronyd gives the NMEA reference clock gpsd feeds; empty
	// skips the check of that feed.
	NMEAName string
}

// Link is one step of the chain the time comes through, for the page.
type Link struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// A sample older than this means a source has stopped feeding chronyd: four
// of the pulse's 16-s polls.
const staleAfter = 64 * time.Second

// gpsd reports about once a second.
const gpsdSilentAfter = 10 * time.Second

// The pulse's signal, judged from its edge rate rather than from chronyd.
const (
	SignalOK      = "ok"
	SignalNone    = "none"
	SignalNoise   = "noise"
	SignalUnknown = "unknown"
)

// A real pulse gives one edge a second. The bounds leave room for a reading
// that straddles an edge; hum gives 50 to 120.
const (
	minPulseRate = 0.5
	maxPulseRate = 1.5
)

// Result is the level and the reasons for it, worst first.
type Result struct {
	Level   Level    `json:"level"`
	Reasons []string `json:"reasons"`
	// The facts the events follow.
	PulseSelected bool `json:"pulse_selected"`
	// SignalOK, SignalNone, SignalNoise or SignalUnknown.
	PulseSignal string `json:"pulse_signal"`
	Source      string `json:"source"`
	Fix3D       bool   `json:"fix_3d"`
	// The chain from the GPS to chronyd, link by link.
	Chain []Link `json:"chain"`
}

// Evaluate applies the thresholds to one reading.
func Evaluate(in Input, th Thresholds) Result {
	r := Result{Level: Green, Fix3D: in.Fix >= gpsd.Mode3D, PulseSignal: SignalUnknown}
	worsen := func(l Level, reason string) {
		if l.rank() > r.Level.rank() {
			r.Level = l
		}
		r.Reasons = append(r.Reasons, reason)
	}

	// The wire first: it is judged whatever chronyd says, because chronyd
	// keeps a noisy pulse selected.
	if in.PulseRate != nil {
		switch rate := *in.PulseRate; {
		case rate > maxPulseRate:
			r.PulseSignal = SignalNoise
			worsen(Red, fmt.Sprintf("the pulse's input is noise: %.0f edges a second, not 1 (a loose wire?)", rate))
		case rate < minPulseRate:
			r.PulseSignal = SignalNone
			worsen(Red, "no pulse on the pulse's input")
		default:
			r.PulseSignal = SignalOK
		}
	}

	link := func(name string, ok bool, detail string) {
		r.Chain = append(r.Chain, Link{Name: name, OK: ok, Detail: detail})
	}

	// gpsd, before chronyd, so the chain reads from the GPS down.
	gpsdOK := in.GPSConnected && in.GPSReportAge >= 0 && in.GPSReportAge <= gpsdSilentAfter
	switch {
	case !in.GPSConnected:
		link("gpsd", false, "not answering")
		worsen(Red, "gpsd is not answering")
	case in.GPSReportAge < 0:
		link("gpsd", false, "connected, no report yet")
	case in.GPSReportAge > gpsdSilentAfter:
		link("gpsd", false, fmt.Sprintf("no report for %d s", int(in.GPSReportAge.Seconds())))
		worsen(Red, fmt.Sprintf("gpsd has sent no report for %d s: is the GPS powered?", int(in.GPSReportAge.Seconds())))
	default:
		link("gpsd", true, "reporting")
	}
	switch r.PulseSignal {
	case SignalOK:
		link("pulse on the wire", true, "one edge a second")
	case SignalNoise:
		link("pulse on the wire", false, "noise")
	case SignalNone:
		link("pulse on the wire", false, "no edges")
	}

	if in.ChronyErr != nil {
		link("chrony", false, "not answering")
		worsen(Red, "chrony is not answering")
		r.Source = ""
		return r
	}
	link("chrony", true, "answering")
	tr := in.Chrony.Tracking
	r.Source = tr.RefName

	// gpsd's time into chronyd: it numbers the pulse's seconds, so without
	// it chronyd takes no pulse samples. gpsd can stop feeding it while still
	// reporting (seen after the GPS lost power and came back a day out).
	if in.NMEAName != "" {
		if n, ok := in.Chrony.Source(in.NMEAName); ok {
			if n.Samples == 0 || time.Duration(n.LastRx)*time.Second > staleAfter {
				link("gpsd → chrony", false, fmt.Sprintf("last time of day %d s ago", n.LastRx))
				if r.Fix3D && gpsdOK {
					worsen(Red, fmt.Sprintf("gpsd is not passing the time to chrony: its last %s sample is %d s old", in.NMEAName, n.LastRx))
				}
			} else {
				link("gpsd → chrony", true, fmt.Sprintf("time of day %d s ago", n.LastRx))
			}
		} else {
			link("gpsd → chrony", false, "chrony has no "+in.NMEAName+" source")
		}
	}
	if !tr.Synced {
		worsen(Red, "chrony is not synchronised")
	}

	pulse, found := in.Chrony.Source(in.PulseName)
	// chronyd keeps a pulse it preferred selected long after its samples
	// stop, coasting on the last: selected is not enough.
	stale := found && time.Duration(pulse.LastRx)*time.Second > staleAfter
	r.PulseSelected = found && pulse.Selected && !stale
	if found {
		link("chrony's pulse sample", !stale, fmt.Sprintf("%d s ago", pulse.LastRx))
	}
	switch {
	case found && pulse.Selected && stale:
		worsen(Red, fmt.Sprintf("chrony has taken no pulse sample for %d s; it is coasting on the last", pulse.LastRx))
	case !found:
		worsen(Red, fmt.Sprintf("chrony has no %s source", in.PulseName))
	case !pulse.Selected:
		using := tr.RefName
		if using == "" {
			using = "nothing"
		}
		worsen(Red, fmt.Sprintf("the pulse is not selected; chrony is using %s", using))
	case pulse.Samples == 0:
		worsen(Amber, "the pulse has no statistics yet")
	case pulse.StdDev > th.Poor:
		worsen(Red, fmt.Sprintf("the pulse's standard deviation is %s, over %s", Micro(pulse.StdDev), Micro(th.Poor)))
	case pulse.StdDev > th.Good:
		worsen(Amber, fmt.Sprintf("the pulse's standard deviation is %s, over %s", Micro(pulse.StdDev), Micro(th.Good)))
	}
	if r.PulseSelected && tr.Stratum != 1 {
		worsen(Red, fmt.Sprintf("stratum %d, not 1", tr.Stratum))
	}

	if !r.Fix3D {
		if r.PulseSelected && r.PulseSignal != SignalNone && r.PulseSignal != SignalNoise {
			worsen(Amber, "no 3D fix; the pulse still holds")
		} else {
			worsen(Amber, "no 3D fix")
		}
	}
	return r
}

// Micro formats seconds as microseconds for a reason's text.
func Micro(s float64) string {
	return fmt.Sprintf("%.1f µs", s*1e6)
}
