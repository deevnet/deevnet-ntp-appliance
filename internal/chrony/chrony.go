// Package chrony reads chronyd's state over its command port (UDP, localhost).
//
// The command port answers monitoring requests only: tracking, sources and
// sourcestats are what this package sends. It cannot change chronyd, which is
// why it is used instead of the Unix socket (ADR-0059 §3). chrony 4.x refuses
// `clients` and `serverstats` on the port; those come from the clients package.
package chrony

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"time"

	fb "github.com/facebook/time/ntp/chrony"
)

// LeapUnsynchronised is chronyd's leap status when it has no source.
const LeapUnsynchronised = 3

// Tracking is chronyd's view of the system clock (`chronyc tracking`).
type Tracking struct {
	RefName        string    `json:"ref_name"`
	Stratum        int       `json:"stratum"`
	Leap           int       `json:"leap"`
	Synced         bool      `json:"synced"`
	RefTime        time.Time `json:"ref_time"`
	SystemOffset   float64   `json:"system_offset_s"`
	LastOffset     float64   `json:"last_offset_s"`
	RMSOffset      float64   `json:"rms_offset_s"`
	FreqPPM        float64   `json:"freq_ppm"`
	ResidFreqPPM   float64   `json:"resid_freq_ppm"`
	SkewPPM        float64   `json:"skew_ppm"`
	RootDelay      float64   `json:"root_delay_s"`
	RootDispersion float64   `json:"root_dispersion_s"`
	UpdateInterval float64   `json:"update_interval_s"`
}

// Source is one of chronyd's sources (`chronyc sources` and `sourcestats`).
type Source struct {
	Name     string `json:"name"`
	Refclock bool   `json:"refclock"`
	State    string `json:"state"`
	Selected bool   `json:"selected"`
	Stratum  int    `json:"stratum"`
	Poll     int    `json:"poll"`
	Reach    uint16 `json:"reach"`
	LastRx   uint32 `json:"last_rx_s"`
	// Offset of the last sample, and its error bound, in seconds.
	Offset float64 `json:"offset_s"`
	Error  float64 `json:"error_s"`
	// From sourcestats: the standard deviation of the samples, in seconds,
	// and how many there are. Zero samples when chronyd gave no stats.
	StdDev  float64 `json:"std_dev_s"`
	Samples int     `json:"samples"`
}

// Status is one reading of chronyd.
type Status struct {
	Tracking Tracking `json:"tracking"`
	Sources  []Source `json:"sources"`
}

// Source returns the source with the given name, if chronyd has one.
func (s Status) Source(name string) (Source, bool) {
	for _, src := range s.Sources {
		if src.Name == name {
			return src, true
		}
	}
	return Source{}, false
}

// Reader asks chronyd's command port for its status.
type Reader struct {
	Addr    string
	Timeout time.Duration
}

// Read returns chronyd's tracking and every source, each with its stats.
func (r Reader) Read(ctx context.Context) (Status, error) {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 2 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "udp", r.Addr)
	if err != nil {
		return Status{}, fmt.Errorf("chrony: dial %s: %w", r.Addr, err)
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return Status{}, err
	}
	c := &fb.Client{Connection: conn}

	var st Status
	resp, err := c.Communicate(fb.NewTrackingPacket())
	if err != nil {
		return Status{}, fmt.Errorf("chrony: tracking: %w", err)
	}
	tr, ok := resp.(*fb.ReplyTracking)
	if !ok {
		return Status{}, fmt.Errorf("chrony: tracking: unexpected reply %T", resp)
	}
	st.Tracking = trackingFrom(tr.Tracking)

	resp, err = c.Communicate(fb.NewSourcesPacket())
	if err != nil {
		return Status{}, fmt.Errorf("chrony: sources: %w", err)
	}
	srcs, ok := resp.(*fb.ReplySources)
	if !ok {
		return Status{}, fmt.Errorf("chrony: sources: unexpected reply %T", resp)
	}
	for i := 0; i < srcs.NSources; i++ {
		resp, err := c.Communicate(fb.NewSourceDataPacket(int32(i)))
		if err != nil {
			return Status{}, fmt.Errorf("chrony: source %d: %w", i, err)
		}
		sd, ok := resp.(*fb.ReplySourceData)
		if !ok {
			return Status{}, fmt.Errorf("chrony: source %d: unexpected reply %T", i, resp)
		}
		src := sourceFrom(sd.SourceData)
		// A source too new to have stats answers with an error; it keeps
		// zero samples rather than failing the whole reading.
		if resp, err := c.Communicate(fb.NewSourceStatsPacket(int32(i))); err == nil {
			if ss, ok := resp.(*fb.ReplySourceStats); ok {
				src.StdDev = ss.StandardDeviation
				src.Samples = int(ss.NSamples)
			}
		}
		st.Sources = append(st.Sources, src)
	}
	return st, nil
}

func trackingFrom(t fb.Tracking) Tracking {
	name := fb.RefidToString(t.RefID)
	// A server is named by its address; a reference clock (stratum 1) by
	// the ASCII refid chronyd gave it, such as PPS.
	if ip := t.IPAddr; ip != nil && !ip.IsUnspecified() && t.Stratum != 1 {
		name = ip.String()
	}
	return Tracking{
		RefName:        name,
		Stratum:        int(t.Stratum),
		Leap:           int(t.LeapStatus),
		Synced:         t.LeapStatus != LeapUnsynchronised,
		RefTime:        t.RefTime,
		SystemOffset:   t.CurrentCorrection,
		LastOffset:     t.LastOffset,
		RMSOffset:      t.RMSOffset,
		FreqPPM:        t.FreqPPM,
		ResidFreqPPM:   t.ResidFreqPPM,
		SkewPPM:        t.SkewPPM,
		RootDelay:      t.RootDelay,
		RootDispersion: t.RootDispersion,
		UpdateInterval: t.LastUpdateInterval,
	}
}

// StateName gives a source's state in chronyc's words, with its symbol. The
// client library's own names date from before chrony 4 and no longer match
// (checked against chronyc 4.3 on the lab server, 2026-12-18).
func StateName(st fb.SourceStateType) string {
	switch st {
	case 0:
		return "* selected"
	case 1:
		return "? not selectable"
	case 2:
		return "x falseticker"
	case 3:
		return "~ jittery"
	case 4:
		return "+ combined"
	case 5:
		return "- not combined"
	}
	return fmt.Sprintf("unknown (%d)", st)
}

func sourceFrom(sd fb.SourceData) Source {
	src := Source{
		State:    StateName(sd.State),
		Selected: sd.State == fb.SourceStateSync,
		Stratum:  int(sd.Stratum),
		Poll:     int(sd.Poll),
		Reach:    sd.Reachability,
		LastRx:   sd.SinceSample,
		Offset:   sd.LatestMeas,
		Error:    sd.LatestMeasErr,
	}
	if sd.IPAddr == nil {
		return src
	}
	if sd.Mode == fb.SourceModeRef {
		// A reference clock's address field carries its refid.
		src.Refclock = true
		src.Name = fb.RefidToString(binary.BigEndian.Uint32(sd.IPAddr.IP[:4]))
	} else if ip := sd.IPAddr.ToNetIP(); ip != nil {
		src.Name = ip.String()
	} else {
		src.Name = sd.IPAddr.String()
	}
	return src
}
