// Package clients reads the client list and server counters that a root
// timer writes for the console.
//
// chrony 4.x answers `clients` and `serverstats` only on its Unix socket, which
// also accepts control commands. So the console does not ask: a fixed systemd
// timer runs `chronyc -c -n clients` and `chronyc -c serverstats` as root every
// minute and writes their output to files the console reads (ADR-0059,
// corrected 2026-12-18). The console stays unable to change chronyd.
package clients

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// File names the timer writes, in the directory the console is given.
const (
	ClientsFile     = "clients.csv"
	ServerStatsFile = "serverstats.csv"
)

// Client is one address that asked chronyd for time.
type Client struct {
	Address string `json:"address"`
	// NTP requests chronyd has counted from it, and how many it dropped
	// (rate limiting).
	Hits    uint64 `json:"hits"`
	Dropped uint64 `json:"dropped"`
	// The average interval between its requests in seconds, and how long
	// ago the last one was; nil when chronyd has no figure.
	Interval *float64 `json:"interval_s"`
	LastSeen *uint64  `json:"last_seen_s"`
}

// ServerStats are chronyd's counters for its server side.
type ServerStats struct {
	NTPReceived uint64 `json:"ntp_received"`
	NTPDropped  uint64 `json:"ntp_dropped"`
}

// Report is the client list with the time it was written.
type Report struct {
	Clients     []Client     `json:"clients"`
	ServerStats *ServerStats `json:"server_stats"`
	// When the timer last wrote the files; zero if it never has.
	UpdatedAt time.Time `json:"updated_at"`
}

// Read reads the files in dir. Missing files are not an error: the timer may
// not have run yet, and the report says so with a zero UpdatedAt.
func Read(dir string) (Report, error) {
	var rep Report
	f, err := os.Open(filepath.Join(dir, ClientsFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return rep, nil
	case err != nil:
		return rep, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		rep.UpdatedAt = fi.ModTime()
	}
	if rep.Clients, err = ParseClients(f); err != nil {
		return rep, err
	}
	sf, err := os.Open(filepath.Join(dir, ServerStatsFile))
	if err == nil {
		defer sf.Close()
		if ss, err := ParseServerStats(sf); err == nil {
			rep.ServerStats = &ss
		}
	}
	return rep, nil
}

// ParseClients parses `chronyc -c -n clients`. Rows with no NTP requests
// (addresses that only sent commands, such as the console's own) are left out.
//
// Fields: address, NTP hits, NTP drops, NTP interval (log2 s), NTP burst
// interval, NTP last (s ago), then the same for commands.
func ParseClients(r io.Reader) ([]Client, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	var out []Client
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("clients: %w", err)
		}
		if len(rec) < 6 {
			return nil, fmt.Errorf("clients: %d fields in %q, want at least 6", len(rec), strings.Join(rec, ","))
		}
		hits, err := strconv.ParseUint(rec[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("clients: hits %q: %w", rec[1], err)
		}
		if hits == 0 {
			continue
		}
		drop, _ := strconv.ParseUint(rec[2], 10, 64)
		c := Client{Address: rec[0], Hits: hits, Dropped: drop}
		// chronyc prints 127 for an interval it has no figure for.
		if l2, err := strconv.ParseInt(rec[3], 10, 8); err == nil && l2 != 127 {
			v := math.Pow(2, float64(l2))
			c.Interval = &v
		}
		// and 2^32-1 for a time it has none for.
		if last, err := strconv.ParseUint(rec[5], 10, 64); err == nil && last != math.MaxUint32 {
			c.LastSeen = &last
		}
		out = append(out, c)
	}
	return out, nil
}

// ParseServerStats parses `chronyc -c serverstats`: its first two fields are
// NTP packets received and dropped in every chrony 4 release.
func ParseServerStats(r io.Reader) (ServerStats, error) {
	rec, err := csv.NewReader(r).Read()
	if err != nil {
		return ServerStats{}, fmt.Errorf("serverstats: %w", err)
	}
	if len(rec) < 2 {
		return ServerStats{}, fmt.Errorf("serverstats: %d fields, want at least 2", len(rec))
	}
	var ss ServerStats
	if ss.NTPReceived, err = strconv.ParseUint(rec[0], 10, 64); err != nil {
		return ServerStats{}, fmt.Errorf("serverstats: %w", err)
	}
	if ss.NTPDropped, err = strconv.ParseUint(rec[1], 10, 64); err != nil {
		return ServerStats{}, fmt.Errorf("serverstats: %w", err)
	}
	return ss, nil
}
