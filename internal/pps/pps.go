// Package pps counts the edges the kernel timestamps on the pulse's input,
// so the console can tell a real pulse (one edge a second) from a loose wire
// picking up mains hum (tens of edges a second) or no pulse at all. chronyd
// cannot be trusted with that: fed hum, its filter averages the edges to
// about zero and it keeps the pulse selected.
package pps

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultPath is the kernel's assert record for the first PPS device:
// "<seconds>.<nanoseconds>#<sequence>".
const DefaultPath = "/sys/class/pps/pps0/assert"

// ParseAssert returns the sequence number from an assert record.
func ParseAssert(b []byte) (uint64, error) {
	s := strings.TrimSpace(string(b))
	i := strings.LastIndexByte(s, '#')
	if i < 0 {
		return 0, fmt.Errorf("pps: no sequence in %q", s)
	}
	n, err := strconv.ParseUint(s[i+1:], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("pps: sequence in %q: %w", s, err)
	}
	return n, nil
}

// Counter turns successive reads of the sequence into a rate of edges a
// second. It is used from one goroutine.
type Counter struct {
	Path string
	// Read replaces reading Path, for tests.
	Read func() ([]byte, error)

	seq  uint64
	at   time.Time
	have bool
}

// Rate reads the sequence at now and returns the edges a second since the
// last call. ok is false on the first call, after a read error, or when the
// sequence went backwards (the device was re-created).
func (c *Counter) Rate(now time.Time) (rate float64, ok bool, err error) {
	read := c.Read
	if read == nil {
		read = func() ([]byte, error) { return os.ReadFile(c.Path) }
	}
	b, err := read()
	if err != nil {
		c.have = false
		return 0, false, err
	}
	seq, err := ParseAssert(b)
	if err != nil {
		c.have = false
		return 0, false, err
	}
	prevSeq, prevAt, had := c.seq, c.at, c.have
	c.seq, c.at, c.have = seq, now, true
	dt := now.Sub(prevAt).Seconds()
	if !had || seq < prevSeq || dt <= 0 {
		return 0, false, nil
	}
	return float64(seq-prevSeq) / dt, true, nil
}
