// Package health decides green, amber or red from one reading, with the fixed
// thresholds from the stratum 1's phase 1 results (ADR-0059 §8).
package health

import (
	"fmt"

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
}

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

	if in.ChronyErr != nil {
		worsen(Red, "chrony is not answering")
		r.Source = ""
		return r
	}
	tr := in.Chrony.Tracking
	r.Source = tr.RefName
	if !tr.Synced {
		worsen(Red, "chrony is not synchronised")
	}

	pulse, found := in.Chrony.Source(in.PulseName)
	r.PulseSelected = found && pulse.Selected
	switch {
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
		if r.PulseSelected {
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
