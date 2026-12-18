// Package gpsd follows gpsd's JSON reports on localhost.
//
// It sends gpsd one request, to stream reports (?WATCH), and nothing else, so
// it cannot change the receiver's settings (ADR-0059 §3). It keeps the latest
// fix and sky view. It keeps no position: the console has no need of where the
// antenna is, and the page is open to the LAN.
package gpsd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

// Fix modes, as gpsd numbers them.
const (
	ModeUnknown = 0
	ModeNoFix   = 1
	Mode2D      = 2
	Mode3D      = 3
)

// Satellite is one satellite in the sky view.
type Satellite struct {
	PRN       int     `json:"prn"`
	GNSS      int     `json:"gnss_id"`
	Elevation float64 `json:"elevation"`
	Azimuth   float64 `json:"azimuth"`
	Signal    float64 `json:"signal_dbhz"`
	Used      bool    `json:"used"`
}

// State is what gpsd last reported.
type State struct {
	Connected bool `json:"connected"`
	// Mode is the fix: 0 unknown, 1 none, 2 two-dimensional, 3 three-dimensional.
	Mode int `json:"mode"`
	// Time the receiver gave with its last fix report.
	FixTime time.Time `json:"fix_time"`
	// When the last fix report arrived; zero if none yet.
	FixSeen time.Time `json:"fix_seen"`
	// Estimated horizontal and time error of the fix, as gpsd gives them.
	EPH        float64     `json:"eph_m"`
	EPT        float64     `json:"ept_s"`
	Satellites []Satellite `json:"satellites"`
	SkySeen    time.Time   `json:"sky_seen"`
	Device     string      `json:"device"`
	Driver     string      `json:"driver"`
}

// Used counts the satellites in the fix.
func (s State) Used() int {
	n := 0
	for _, sat := range s.Satellites {
		if sat.Used {
			n++
		}
	}
	return n
}

// FixMode is the fix mode, or none if gpsd is gone or its last fix is older
// than maxAge.
func (s State) FixMode(now time.Time, maxAge time.Duration) int {
	if !s.Connected || s.FixSeen.IsZero() || now.Sub(s.FixSeen) > maxAge {
		return ModeNoFix
	}
	return s.Mode
}

type report struct {
	Class      string           `json:"class"`
	Device     string           `json:"device"`
	Mode       int              `json:"mode"`
	Time       string           `json:"time"`
	EPH        float64          `json:"eph"`
	EPT        float64          `json:"ept"`
	Satellites *[]skySatellite  `json:"satellites"`
	Devices    []deviceReport   `json:"devices"`
	Driver     string           `json:"driver"`
}

type skySatellite struct {
	PRN    int     `json:"PRN"`
	GNSSID int     `json:"gnssid"`
	El     float64 `json:"el"`
	Az     float64 `json:"az"`
	SS     float64 `json:"ss"`
	Used   bool    `json:"used"`
}

type deviceReport struct {
	Path   string `json:"path"`
	Driver string `json:"driver"`
}

// Apply folds one JSON report from gpsd into s. Reports of other classes are
// ignored; a report that does not parse is an error and changes nothing.
func (s *State) Apply(line []byte, now time.Time) error {
	var r report
	if err := json.Unmarshal(line, &r); err != nil {
		return fmt.Errorf("gpsd: %w", err)
	}
	switch r.Class {
	case "TPV":
		s.Mode = r.Mode
		s.EPH = r.EPH
		s.EPT = r.EPT
		s.FixSeen = now
		if t, err := time.Parse(time.RFC3339Nano, r.Time); err == nil {
			s.FixTime = t
		}
		if r.Device != "" {
			s.Device = r.Device
		}
	case "SKY":
		// gpsd sends some SKY reports with only dilutions of precision; only
		// one with a satellite list replaces the sky view.
		if r.Satellites == nil {
			return nil
		}
		sats := make([]Satellite, 0, len(*r.Satellites))
		for _, x := range *r.Satellites {
			sats = append(sats, Satellite{
				PRN: x.PRN, GNSS: x.GNSSID, Elevation: x.El, Azimuth: x.Az,
				Signal: x.SS, Used: x.Used,
			})
		}
		s.Satellites = sats
		s.SkySeen = now
	case "DEVICES":
		if len(r.Devices) > 0 {
			s.Device = r.Devices[0].Path
			s.Driver = r.Devices[0].Driver
		}
	case "DEVICE":
		if r.Driver != "" {
			s.Driver = r.Driver
		}
	}
	return nil
}

// watch is the only request this package ever sends.
const watch = `?WATCH={"enable":true,"json":true};` + "\n"

// Follower keeps a State current from gpsd, reconnecting when it goes away.
type Follower struct {
	Addr string
	Now  func() time.Time

	mu    sync.RWMutex
	state State
}

// State returns a copy of the latest state.
func (f *Follower) State() State {
	f.mu.RLock()
	defer f.mu.RUnlock()
	s := f.state
	s.Satellites = append([]Satellite(nil), f.state.Satellites...)
	return s
}

func (f *Follower) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Run follows gpsd until ctx ends. Errors are passed to logf and retried.
func (f *Follower) Run(ctx context.Context, logf func(string, ...any)) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := f.follow(ctx)
		f.mu.Lock()
		f.state.Connected = false
		f.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		logf("gpsd: %v; retrying in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (f *Follower) follow(ctx context.Context) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", f.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	if _, err := conn.Write([]byte(watch)); err != nil {
		return err
	}
	f.mu.Lock()
	f.state.Connected = true
	f.mu.Unlock()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for {
		// gpsd reports every second while the receiver talks; silence this
		// long means the connection is dead.
		if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return err
		}
		if !sc.Scan() {
			if err := sc.Err(); err != nil {
				return err
			}
			return fmt.Errorf("gpsd closed the connection")
		}
		f.mu.Lock()
		// A line that does not parse is skipped; the stream goes on.
		_ = f.state.Apply(sc.Bytes(), f.now())
		f.mu.Unlock()
	}
}
