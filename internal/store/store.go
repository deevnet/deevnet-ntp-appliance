// Package store keeps the appliance's history in SQLite on the card.
//
// One row a minute, written in batches (Flush) to keep writes to the card
// small, and deleted after the retention (ADR-0059 §2). Events are rare and
// are written as they happen. Rows not yet flushed are still answered.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Agg is the minimum, median and maximum of one measure over a period. A nil
// Agg means no sample in the period had the measure.
type Agg struct {
	Min float64 `json:"min"`
	Med float64 `json:"med"`
	Max float64 `json:"max"`
}

// Minute is one minute of samples.
type Minute struct {
	T time.Time `json:"t"`
	N int       `json:"n"`
	// The pulse's offset, its standard deviation (jitter), in seconds, and
	// the clock's frequency error, in ppm.
	Offset *Agg `json:"offset"`
	Jitter *Agg `json:"jitter"`
	Freq   *Agg `json:"freq"`
	// The worst level, the lowest stratum seen, and the most satellites.
	Level    string `json:"level"`
	Stratum  int    `json:"stratum"`
	SatsUsed int    `json:"sats_used"`
	SatsSeen int    `json:"sats_seen"`
	Fix      int    `json:"fix"`
}

// Event is one change worth a line in the log.
type Event struct {
	ID     int64     `json:"id"`
	T      time.Time `json:"t"`
	Kind   string    `json:"kind"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Detail string    `json:"detail"`
}

const schema = `
CREATE TABLE IF NOT EXISTS minutes (
	ts INTEGER PRIMARY KEY,
	n INTEGER NOT NULL,
	offset_min REAL, offset_med REAL, offset_max REAL,
	jitter_min REAL, jitter_med REAL, jitter_max REAL,
	freq_min REAL, freq_med REAL, freq_max REAL,
	level TEXT NOT NULL,
	stratum INTEGER NOT NULL,
	sats_used INTEGER NOT NULL,
	sats_seen INTEGER NOT NULL,
	fix INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts INTEGER NOT NULL,
	kind TEXT NOT NULL,
	from_value TEXT NOT NULL,
	to_value TEXT NOT NULL,
	detail TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_ts ON events (ts);
PRAGMA user_version = 1;
`

// Store is the history database and the rows waiting to be written.
type Store struct {
	db        *sql.DB
	retention time.Duration

	mu      sync.Mutex
	pending []Minute
}

// Open opens or creates the database at path.
func Open(path string, retention time.Duration) (*Store, error) {
	// WAL with synchronous=NORMAL: a batch is one commit, and a power cut
	// loses at most the last batch, never the file.
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	return &Store{db: db, retention: retention}, nil
}

// Close writes what is pending and closes the database.
func (s *Store) Close(now time.Time) error {
	ferr := s.Flush(context.Background(), now)
	cerr := s.db.Close()
	if ferr != nil {
		return ferr
	}
	return cerr
}

// AddMinute queues a minute for the next Flush.
func (s *Store) AddMinute(m Minute) {
	s.mu.Lock()
	s.pending = append(s.pending, m)
	s.mu.Unlock()
}

// Pending is how many minutes wait for the next Flush.
func (s *Store) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

func nullable(a *Agg) (any, any, any) {
	if a == nil {
		return nil, nil, nil
	}
	return a.Min, a.Med, a.Max
}

// Flush writes the pending minutes in one transaction, then deletes rows and
// events older than the retention.
func (s *Store) Flush(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	batch := s.pending
	s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(batch) > 0 {
		stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO minutes VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, m := range batch {
			o1, o2, o3 := nullable(m.Offset)
			j1, j2, j3 := nullable(m.Jitter)
			f1, f2, f3 := nullable(m.Freq)
			if _, err := stmt.ExecContext(ctx, m.T.Unix(), m.N, o1, o2, o3, j1, j2, j3, f1, f2, f3,
				m.Level, m.Stratum, m.SatsUsed, m.SatsSeen, m.Fix); err != nil {
				return fmt.Errorf("store: insert: %w", err)
			}
		}
	}
	cut := now.Add(-s.retention).Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM minutes WHERE ts < ?`, cut); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE ts < ?`, cut); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	s.pending = s.pending[len(batch):]
	s.mu.Unlock()
	return nil
}

// AddEvent writes one event now.
func (s *Store) AddEvent(ctx context.Context, e Event) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO events (ts, kind, from_value, to_value, detail) VALUES (?,?,?,?,?)`,
		e.T.Unix(), e.Kind, e.From, e.To, e.Detail)
	return err
}

// Events returns up to limit events, newest first.
func (s *Store) Events(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, ts, kind, from_value, to_value, detail FROM events ORDER BY ts DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var ts int64
		if err := rows.Scan(&e.ID, &ts, &e.Kind, &e.From, &e.To, &e.Detail); err != nil {
			return nil, err
		}
		e.T = time.Unix(ts, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func agg(min, med, max sql.NullFloat64) *Agg {
	if !med.Valid {
		return nil
	}
	return &Agg{Min: min.Float64, Med: med.Float64, Max: max.Float64}
}

// Minutes returns the minutes in [from, to), written or pending, oldest first.
func (s *Store) Minutes(ctx context.Context, from, to time.Time) ([]Minute, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ts, n, offset_min, offset_med, offset_max, jitter_min, jitter_med, jitter_max,
		freq_min, freq_med, freq_max, level, stratum, sats_used, sats_seen, fix
		FROM minutes WHERE ts >= ? AND ts < ? ORDER BY ts`, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byT := map[int64]Minute{}
	for rows.Next() {
		var m Minute
		var ts int64
		var o1, o2, o3, j1, j2, j3, f1, f2, f3 sql.NullFloat64
		if err := rows.Scan(&ts, &m.N, &o1, &o2, &o3, &j1, &j2, &j3, &f1, &f2, &f3,
			&m.Level, &m.Stratum, &m.SatsUsed, &m.SatsSeen, &m.Fix); err != nil {
			return nil, err
		}
		m.T = time.Unix(ts, 0).UTC()
		m.Offset, m.Jitter, m.Freq = agg(o1, o2, o3), agg(j1, j2, j3), agg(f1, f2, f3)
		byT[ts] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	for _, m := range s.pending {
		if !m.T.Before(from) && m.T.Before(to) {
			byT[m.T.Unix()] = m
		}
	}
	s.mu.Unlock()
	out := make([]Minute, 0, len(byT))
	for _, m := range byT {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T.Before(out[j].T) })
	return out, nil
}

// Buckets folds minutes into buckets of the given width: each measure's
// lowest minimum, highest maximum and the median of the minutes' medians;
// the worst level; the lowest stratum; the fewest satellites used.
func Buckets(ms []Minute, width time.Duration) []Minute {
	var out []Minute
	var group []Minute
	emit := func() {
		if len(group) == 0 {
			return
		}
		b := Minute{T: group[0].T.Truncate(width), Level: "green", Stratum: math.MaxInt32, SatsUsed: math.MaxInt32, Fix: math.MaxInt32}
		var off, jit, frq []*Agg
		for _, m := range group {
			b.N += m.N
			off, jit, frq = append(off, m.Offset), append(jit, m.Jitter), append(frq, m.Freq)
			if worse(m.Level, b.Level) {
				b.Level = m.Level
			}
			b.Stratum = min(b.Stratum, m.Stratum)
			b.SatsUsed = min(b.SatsUsed, m.SatsUsed)
			b.SatsSeen = max(b.SatsSeen, m.SatsSeen)
			b.Fix = min(b.Fix, m.Fix)
		}
		b.Offset, b.Jitter, b.Freq = fold(off), fold(jit), fold(frq)
		out = append(out, b)
		group = group[:0]
	}
	for _, m := range ms {
		if len(group) > 0 && !m.T.Truncate(width).Equal(group[0].T.Truncate(width)) {
			emit()
		}
		group = append(group, m)
	}
	emit()
	return out
}

func fold(as []*Agg) *Agg {
	var r *Agg
	var meds []float64
	for _, a := range as {
		if a == nil {
			continue
		}
		if r == nil {
			r = &Agg{Min: a.Min, Max: a.Max}
		}
		r.Min = math.Min(r.Min, a.Min)
		r.Max = math.Max(r.Max, a.Max)
		meds = append(meds, a.Med)
	}
	if r != nil {
		r.Med = Median(meds)
	}
	return r
}

var levelRank = map[string]int{"green": 0, "amber": 1, "red": 2}

func worse(a, b string) bool { return levelRank[a] > levelRank[b] }

// Median returns the median of xs (which it sorts), or 0 for none.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sort.Float64s(xs)
	n := len(xs)
	if n%2 == 1 {
		return xs[n/2]
	}
	return (xs[n/2-1] + xs[n/2]) / 2
}
