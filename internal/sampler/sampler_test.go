package sampler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/chrony"
	"github.com/deevnet/deevnet-ntp-appliance/internal/gpsd"
	"github.com/deevnet/deevnet-ntp-appliance/internal/health"
	"github.com/deevnet/deevnet-ntp-appliance/internal/store"
)

type fakeChrony struct {
	st  chrony.Status
	err error
}

func (f *fakeChrony) Read(context.Context) (chrony.Status, error) { return f.st, f.err }

type fakeGPS struct{ s gpsd.State }

func (f *fakeGPS) State() gpsd.State { return f.s }

type sink struct {
	mu      sync.Mutex
	minutes []store.Minute
	events  []store.Event
}

func (s *sink) AddMinute(m store.Minute) {
	s.mu.Lock()
	s.minutes = append(s.minutes, m)
	s.mu.Unlock()
}
func (s *sink) AddEvent(_ context.Context, e store.Event) error {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	return nil
}
func (s *sink) Flush(context.Context, time.Time) error { return nil }

func locked() chrony.Status {
	return chrony.Status{
		Tracking: chrony.Tracking{RefName: "PPS", Stratum: 1, Synced: true, FreqPPM: 1.9},
		Sources:  []chrony.Source{{Name: "PPS", Refclock: true, Selected: true, Offset: 60e-9, StdDev: 0.2e-6, Samples: 8}},
	}
}

func fallen() chrony.Status {
	return chrony.Status{
		Tracking: chrony.Tracking{RefName: "129.6.15.28", Stratum: 2, Synced: true, FreqPPM: 1.9},
		Sources:  []chrony.Source{{Name: "PPS", Refclock: true, State: "? not selectable"}, {Name: "129.6.15.28", Selected: true}},
	}
}

func setup() (*Sampler, *fakeChrony, *fakeGPS, *sink) {
	c := &fakeChrony{st: locked()}
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	g := &fakeGPS{s: gpsd.State{Connected: true, Mode: gpsd.Mode3D, FixSeen: base.Add(100 * time.Hour),
		Satellites: []gpsd.Satellite{{PRN: 1, Used: true}, {PRN: 2, Used: true}, {PRN: 3}}}}
	k := &sink{}
	s := New(Config{Interval: 16 * time.Second, FlushEvery: 5 * time.Minute, Live: time.Hour, FixMaxAge: 1000 * time.Hour,
		PulseName: "PPS", Thresholds: health.Default}, c, g, k, func(string, ...any) {})
	return s, c, g, k
}

// Unplugging the pulse, as the v1 soak does: red, logged, and back to green.
func TestPulseLostAndRecovered(t *testing.T) {
	s, c, _, k := setup()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.Step(ctx, t0)
	if s.Latest().Health.Level != health.Green {
		t.Fatalf("start %v", s.Latest().Health)
	}
	c.st = fallen()
	s.Step(ctx, t0.Add(16*time.Second))
	if s.Latest().Health.Level != health.Red {
		t.Fatalf("pulse gone: %v", s.Latest().Health)
	}
	c.st = locked()
	s.Step(ctx, t0.Add(32*time.Second))
	if s.Latest().Health.Level != health.Green {
		t.Fatalf("pulse back: %v", s.Latest().Health)
	}
	kinds := map[string]int{}
	for _, e := range k.events {
		kinds[e.Kind+":"+e.From+">"+e.To]++
	}
	for _, want := range []string{"health:green>red", "health:red>green", "pulse:selected>lost", "pulse:lost>selected", "source:PPS>129.6.15.28", "source:129.6.15.28>PPS"} {
		if kinds[want] != 1 {
			t.Errorf("event %s logged %d times; all: %v", want, kinds[want], kinds)
		}
	}
}

func TestMinutesClosedAndLiveKept(t *testing.T) {
	s, c, _, k := setup()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 8; i++ { // two minutes of readings
		if i == 2 {
			c.err = errors.New("timeout")
		} else {
			c.err = nil
		}
		s.Step(ctx, t0.Add(time.Duration(i)*15*time.Second))
	}
	if len(k.minutes) != 1 {
		t.Fatalf("%d minutes closed, want 1 (the second is in progress)", len(k.minutes))
	}
	m := k.minutes[0]
	if m.N != 4 || m.Level != "red" || m.Offset == nil || m.Offset.Med != 60e-9 || m.SatsUsed != 2 || m.SatsSeen != 3 {
		t.Errorf("minute %+v", m)
	}
	if got := len(s.Live()); got != 8 {
		t.Errorf("%d live samples, want 8", got)
	}
	s.Step(ctx, t0.Add(2*time.Hour))
	if got := len(s.Live()); got != 1 {
		t.Errorf("live samples older than an hour must go: %d left", got)
	}
}

func TestFoldWithoutPulse(t *testing.T) {
	m := Fold([]Sample{{T: time.Unix(60, 0), Level: health.Red}, {T: time.Unix(75, 0), Level: health.Amber}})
	if m.Offset != nil || m.Jitter != nil || m.Level != "red" || m.N != 2 {
		t.Fatalf("%+v", m)
	}
}

// The PPS wire pulled at the GPS end, left dangling from the Pi: it picks up
// mains hum, and chronyd keeps the pulse selected. The edge rate turns the
// console red and logs it, and recovery is logged too.
func TestPulseInputNoise(t *testing.T) {
	s, _, _, k := setup()
	rates := []float64{1, 1, 64, 1}
	i := 0
	s.cfg.PulseRate = func(time.Time) (float64, bool, error) {
		if i == 0 {
			i++
			return 0, false, nil // the first read has no rate
		}
		r := rates[i-1]
		i++
		return r, true, nil
	}
	ctx := context.Background()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	want := []health.Level{health.Green, health.Green, health.Green, health.Red, health.Green}
	for n, w := range want {
		s.Step(ctx, t0.Add(time.Duration(n)*16*time.Second))
		if got := s.Latest().Health; got.Level != w || !got.PulseSelected {
			t.Fatalf("step %d: %+v, want %s with chrony still on the pulse", n, got, w)
		}
	}
	kinds := map[string]int{}
	for _, e := range k.events {
		kinds[e.Kind+":"+e.From+">"+e.To]++
	}
	for _, w := range []string{"health:green>red", "health:red>green", "signal:ok>noise", "signal:noise>ok"} {
		if kinds[w] != 1 {
			t.Errorf("event %s logged %d times; all: %v", w, kinds[w], kinds)
		}
	}
	if kinds["pulse:selected>lost"] != 0 {
		t.Errorf("chrony never dropped the pulse; no pulse event expected: %v", kinds)
	}
}

// chrony keeps a pulse whose samples have stopped as its reference, coasting:
// the event says so, rather than "now PPS".
func TestCoastingEvent(t *testing.T) {
	s, c, _, k := setup()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.Step(ctx, t0)
	st := locked()
	st.Sources[0].LastRx = 300
	c.st = st
	s.Step(ctx, t0.Add(16*time.Second))
	var got string
	for _, e := range k.events {
		if e.Kind == "pulse" {
			got = e.Detail
		}
	}
	if got != "chrony has taken no new pulse sample; it is coasting on the last" {
		t.Fatalf("pulse event %q; all %+v", got, k.events)
	}
}
