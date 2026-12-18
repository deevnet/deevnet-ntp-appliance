// Package sampler reads chronyd and gpsd on a fixed interval, judges each
// reading, keeps the last hour of samples in memory, folds them into one row a
// minute for the store, and logs every change of state as an event.
package sampler

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/chrony"
	"github.com/deevnet/deevnet-ntp-appliance/internal/gpsd"
	"github.com/deevnet/deevnet-ntp-appliance/internal/health"
	"github.com/deevnet/deevnet-ntp-appliance/internal/store"
)

// ChronyReader is what the sampler needs from chronyd.
type ChronyReader interface {
	Read(ctx context.Context) (chrony.Status, error)
}

// GPSState is what the sampler needs from gpsd.
type GPSState interface {
	State() gpsd.State
}

// Sink is where minutes and events go.
type Sink interface {
	AddMinute(store.Minute)
	AddEvent(context.Context, store.Event) error
	Flush(context.Context, time.Time) error
}

// Sample is one reading, reduced to what is graphed.
type Sample struct {
	T        time.Time    `json:"t"`
	Offset   *float64     `json:"offset"`
	Jitter   *float64     `json:"jitter"`
	Freq     *float64     `json:"freq"`
	Level    health.Level `json:"level"`
	Stratum  int          `json:"stratum"`
	SatsUsed int          `json:"sats_used"`
	SatsSeen int          `json:"sats_seen"`
	Fix      int          `json:"fix"`
}

// Snapshot is the latest reading in full, for the console's state view.
type Snapshot struct {
	T         time.Time      `json:"t"`
	Health    health.Result  `json:"health"`
	Chrony    *chrony.Status `json:"chrony"`
	ChronyErr string         `json:"chrony_error,omitempty"`
	GPS       gpsd.State     `json:"gps"`
	Fix       int            `json:"fix"`
	// Edges a second on the pulse's input, when measured.
	PulseRate *float64 `json:"pulse_rate"`
	Sample    Sample   `json:"sample"`
}

// Config sets the sampler's timing and names.
type Config struct {
	Interval   time.Duration // between readings: chrony's poll of the pulse
	FlushEvery time.Duration // between writes to the card
	Live       time.Duration // samples kept in memory
	FixMaxAge  time.Duration // a fix report older than this is no fix
	PulseName  string
	// The name chronyd gives the NMEA reference clock gpsd feeds; empty
	// skips the check of that feed.
	NMEAName   string
	Thresholds health.Thresholds
	Version    string
	// PulseRate reads the pulse's input edges a second (pps.Counter.Rate);
	// nil leaves the wire unjudged.
	PulseRate func(time.Time) (float64, bool, error)
}

// Sampler holds the live state.
type Sampler struct {
	cfg    Config
	chrony ChronyReader
	gps    GPSState
	sink   Sink
	logf   func(string, ...any)

	mu      sync.RWMutex
	latest  *Snapshot
	live    []Sample
	minute  []Sample
	prev    *health.Result
	prevFix int

	rateErrLogged bool
}

// New returns a sampler; nothing runs until Run.
func New(cfg Config, c ChronyReader, g GPSState, sink Sink, logf func(string, ...any)) *Sampler {
	return &Sampler{cfg: cfg, chrony: c, gps: g, sink: sink, logf: logf}
}

// Run samples until ctx ends, then writes what is pending.
func (s *Sampler) Run(ctx context.Context) {
	s.event(ctx, time.Now(), "started", "", s.cfg.Version, "the console started")
	// gpsd reports about once a second; give it a moment so the first reading
	// is not judged without a fix it already has.
	s.waitForFix(ctx, 5*time.Second)
	tick := time.NewTicker(s.cfg.Interval)
	defer tick.Stop()
	flush := time.NewTicker(s.cfg.FlushEvery)
	defer flush.Stop()
	s.Step(ctx, time.Now())
	for {
		select {
		case <-ctx.Done():
			// Close out the minute in progress so a restart loses nothing.
			s.closeMinute()
			s.event(context.Background(), time.Now(), "stopped", s.cfg.Version, "", "the console stopped")
			if err := s.sink.Flush(context.Background(), time.Now()); err != nil {
				s.logf("store: final flush: %v", err)
			}
			return
		case now := <-tick.C:
			s.Step(ctx, now)
		case now := <-flush.C:
			if err := s.sink.Flush(ctx, now); err != nil {
				s.logf("store: flush: %v", err)
			}
		}
	}
}

func (s *Sampler) waitForFix(ctx context.Context, max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if !s.gps.State().FixSeen.IsZero() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Step takes one reading at now.
func (s *Sampler) Step(ctx context.Context, now time.Time) {
	rctx, cancel := context.WithTimeout(ctx, s.cfg.Interval/2)
	st, err := s.chrony.Read(rctx)
	cancel()
	g := s.gps.State()
	fix := g.FixMode(now, s.cfg.FixMaxAge)
	var rate *float64
	if s.cfg.PulseRate != nil {
		r, ok, rerr := s.cfg.PulseRate(now)
		if rerr != nil && !s.rateErrLogged {
			s.logf("pps: %v", rerr)
			s.rateErrLogged = true
		}
		if ok {
			rate = &r
		}
	}
	reportAge := time.Duration(-1)
	if !g.FixSeen.IsZero() {
		reportAge = now.Sub(g.FixSeen)
	}
	res := health.Evaluate(health.Input{
		Chrony: st, ChronyErr: err, Fix: fix, PulseName: s.cfg.PulseName, PulseRate: rate,
		GPSConnected: g.Connected, GPSReportAge: reportAge, NMEAName: s.cfg.NMEAName,
	}, s.cfg.Thresholds)

	smp := Sample{T: now, Level: res.Level, SatsUsed: g.Used(), SatsSeen: len(g.Satellites), Fix: fix}
	snap := &Snapshot{T: now, Health: res, GPS: g, Fix: fix, PulseRate: rate}
	if err != nil {
		snap.ChronyErr = err.Error()
	} else {
		snap.Chrony = &st
		smp.Stratum = st.Tracking.Stratum
		f := st.Tracking.FreqPPM
		smp.Freq = &f
		if p, ok := st.Source(s.cfg.PulseName); ok && p.Samples > 0 {
			o, j := p.Offset, p.StdDev
			smp.Offset, smp.Jitter = &o, &j
		}
	}
	snap.Sample = smp

	s.mu.Lock()
	if len(s.minute) > 0 && !s.minute[0].T.Truncate(time.Minute).Equal(now.Truncate(time.Minute)) {
		s.closeMinuteLocked()
	}
	s.minute = append(s.minute, smp)
	s.live = append(s.live, smp)
	cut := now.Add(-s.cfg.Live)
	i := 0
	for i < len(s.live) && s.live[i].T.Before(cut) {
		i++
	}
	s.live = s.live[i:]
	prev, prevFix := s.prev, s.prevFix
	s.prev, s.prevFix, s.latest = &res, fix, snap
	s.mu.Unlock()

	if prev != nil {
		s.changes(ctx, now, *prev, prevFix, res, fix)
	}
}

func (s *Sampler) changes(ctx context.Context, now time.Time, a health.Result, aFix int, b health.Result, bFix int) {
	if a.Level != b.Level {
		s.event(ctx, now, "health", string(a.Level), string(b.Level), strings.Join(b.Reasons, "; "))
	}
	if a.PulseSelected != b.PulseSelected {
		if b.PulseSelected {
			s.event(ctx, now, "pulse", "lost", "selected", "chrony selected the pulse")
		} else {
			detail := fmt.Sprintf("chrony stopped using the pulse; now %s", orNothing(b.Source))
			if b.Source == s.cfg.PulseName {
				// Still its reference, but with no new samples (health's stale rule).
				detail = "chrony has taken no new pulse sample; it is coasting on the last"
			}
			s.event(ctx, now, "pulse", "selected", "lost", detail)
		}
	}
	// An unknown signal (the first reading, or the counter unreadable) is not
	// a change of the wire's state.
	if a.PulseSignal != b.PulseSignal && a.PulseSignal != health.SignalUnknown && b.PulseSignal != health.SignalUnknown {
		s.event(ctx, now, "signal", a.PulseSignal, b.PulseSignal, signalDetail(b.PulseSignal))
	}
	if aFix != bFix {
		s.event(ctx, now, "fix", fixName(aFix), fixName(bFix), "")
	}
	if a.Source != b.Source {
		s.event(ctx, now, "source", orNothing(a.Source), orNothing(b.Source), "")
	}
}

func signalDetail(sig string) string {
	switch sig {
	case health.SignalNoise:
		return "the pulse's input is noise, not one edge a second"
	case health.SignalNone:
		return "no edges on the pulse's input"
	default:
		return "one edge a second on the pulse's input"
	}
}

func orNothing(s string) string {
	if s == "" {
		return "nothing"
	}
	return s
}

func fixName(m int) string {
	switch m {
	case gpsd.Mode3D:
		return "3D"
	case gpsd.Mode2D:
		return "2D"
	default:
		return "none"
	}
}

func (s *Sampler) event(ctx context.Context, now time.Time, kind, from, to, detail string) {
	if err := s.sink.AddEvent(ctx, store.Event{T: now, Kind: kind, From: from, To: to, Detail: detail}); err != nil {
		s.logf("store: event %s: %v", kind, err)
	}
}

func (s *Sampler) closeMinute() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeMinuteLocked()
}

func (s *Sampler) closeMinuteLocked() {
	if len(s.minute) == 0 {
		return
	}
	s.sink.AddMinute(Fold(s.minute))
	s.minute = nil
}

// Fold reduces one minute's samples to its row.
func Fold(ss []Sample) store.Minute {
	m := store.Minute{T: ss[0].T.Truncate(time.Minute).UTC(), N: len(ss), Level: string(health.Green), Stratum: 99, SatsUsed: 99, Fix: 99}
	var off, jit, frq []float64
	for _, x := range ss {
		if x.Offset != nil {
			off = append(off, *x.Offset)
		}
		if x.Jitter != nil {
			jit = append(jit, *x.Jitter)
		}
		if x.Freq != nil {
			frq = append(frq, *x.Freq)
		}
		if rank(x.Level) > rank(health.Level(m.Level)) {
			m.Level = string(x.Level)
		}
		m.Stratum = min(m.Stratum, x.Stratum)
		m.SatsUsed = min(m.SatsUsed, x.SatsUsed)
		m.SatsSeen = max(m.SatsSeen, x.SatsSeen)
		m.Fix = min(m.Fix, x.Fix)
	}
	m.Offset, m.Jitter, m.Freq = aggOf(off), aggOf(jit), aggOf(frq)
	return m
}

func rank(l health.Level) int {
	switch l {
	case health.Green:
		return 0
	case health.Amber:
		return 1
	default:
		return 2
	}
}

func aggOf(xs []float64) *store.Agg {
	if len(xs) == 0 {
		return nil
	}
	a := &store.Agg{Min: xs[0], Max: xs[0]}
	for _, x := range xs {
		a.Min = min(a.Min, x)
		a.Max = max(a.Max, x)
	}
	a.Med = store.Median(append([]float64(nil), xs...))
	return a
}

// Latest returns the latest reading, or nil before the first.
func (s *Sampler) Latest() *Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.latest
}

// Live returns the samples kept in memory, oldest first.
func (s *Sampler) Live() []Sample {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Sample(nil), s.live...)
}
