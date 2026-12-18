package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

var ctx = context.Background()

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "h.db"), 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}

func minute(t time.Time, off float64, level string) Minute {
	return Minute{T: t, N: 4, Offset: &Agg{off - 1e-7, off, off + 1e-7}, Jitter: &Agg{1e-7, 2e-7, 3e-7}, Freq: &Agg{1.9, 1.91, 1.92},
		Level: level, Stratum: 1, SatsUsed: 8, SatsSeen: 11, Fix: 3}
}

func TestPendingAnsweredThenWritten(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.AddMinute(minute(now.Add(-2*time.Minute), 1e-7, "green"))
	s.AddMinute(minute(now.Add(-time.Minute), 2e-7, "amber"))
	ms, err := s.Minutes(ctx, now.Add(-time.Hour), now)
	if err != nil || len(ms) != 2 {
		t.Fatalf("pending rows must be answered before a flush: %d, %v", len(ms), err)
	}
	if err := s.Flush(ctx, now); err != nil {
		t.Fatal(err)
	}
	if s.Pending() != 0 {
		t.Fatalf("%d still pending", s.Pending())
	}
	ms, _ = s.Minutes(ctx, now.Add(-time.Hour), now)
	if len(ms) != 2 || ms[1].Level != "amber" || ms[1].Offset.Med != 2e-7 || ms[0].T.After(ms[1].T) {
		t.Fatalf("%+v", ms)
	}
}

func TestNullMeasuresSurvive(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.AddMinute(Minute{T: now.Add(-time.Minute), N: 4, Level: "red"})
	s.Flush(ctx, now)
	ms, _ := s.Minutes(ctx, now.Add(-time.Hour), now)
	if len(ms) != 1 || ms[0].Offset != nil || ms[0].Jitter != nil {
		t.Fatalf("a minute with no pulse has no offset: %+v", ms)
	}
}

// The v1 soak checks pruning with an aged row; this is the same check.
func TestPruneAtRetention(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.AddMinute(minute(now.Add(-31*24*time.Hour), 1e-7, "green"))
	s.AddMinute(minute(now.Add(-29*24*time.Hour), 1e-7, "green"))
	s.AddEvent(ctx, Event{T: now.Add(-31 * 24 * time.Hour), Kind: "health", From: "green", To: "red"})
	s.AddEvent(ctx, Event{T: now.Add(-time.Hour), Kind: "health", From: "red", To: "green"})
	if err := s.Flush(ctx, now); err != nil {
		t.Fatal(err)
	}
	ms, _ := s.Minutes(ctx, now.Add(-40*24*time.Hour), now)
	if len(ms) != 1 {
		t.Fatalf("%d minutes kept, want 1", len(ms))
	}
	evs, _ := s.Events(ctx, 10)
	if len(evs) != 1 || evs[0].From != "red" {
		t.Fatalf("events %+v", evs)
	}
}

func TestEventsNewestFirst(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.AddEvent(ctx, Event{T: now.Add(-time.Minute), Kind: "pulse", From: "selected", To: "lost"})
	s.AddEvent(ctx, Event{T: now, Kind: "pulse", From: "lost", To: "selected"})
	evs, err := s.Events(ctx, 10)
	if err != nil || len(evs) != 2 || evs[0].To != "selected" {
		t.Fatalf("%+v %v", evs, err)
	}
}

func TestBuckets(t *testing.T) {
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	ms := []Minute{
		minute(base, 1e-7, "green"),
		minute(base.Add(time.Minute), 5e-7, "amber"),
		minute(base.Add(2*time.Minute), 3e-7, "green"),
		minute(base.Add(30*time.Minute), 2e-7, "green"),
	}
	ms[1].SatsUsed = 5
	bs := Buckets(ms, 30*time.Minute)
	if len(bs) != 2 {
		t.Fatalf("%d buckets, want 2", len(bs))
	}
	b := bs[0]
	if b.N != 12 || b.Level != "amber" || b.SatsUsed != 5 || b.SatsSeen != 11 {
		t.Errorf("bucket %+v", b)
	}
	if b.Offset.Min != 1e-7-1e-7 || b.Offset.Max != 5e-7+1e-7 || b.Offset.Med != 3e-7 {
		t.Errorf("offset %+v", *b.Offset)
	}
}

func TestMedian(t *testing.T) {
	if Median([]float64{3, 1, 2}) != 2 || Median([]float64{4, 1, 3, 2}) != 2.5 || Median(nil) != 0 {
		t.Fatal("median")
	}
}
