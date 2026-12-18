package gpsd

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// Reports in gpsd 3.22's shape. The position is made up: none is kept, and
// none belongs in a public repository.
const (
	tpv     = `{"class":"TPV","device":"/dev/ttyAMA0","status":2,"mode":3,"time":"2026-12-18T10:26:27.000Z","ept":0.005,"lat":0.5,"lon":0.5,"alt":10.0,"eph":4.370}`
	skyFull = `{"class":"SKY","device":"/dev/ttyAMA0","hdop":0.92,"nSat":3,"uSat":2,"satellites":[{"PRN":10,"el":80.0,"az":87.0,"ss":19.0,"used":true,"gnssid":0,"svid":10},{"PRN":32,"el":66.0,"az":311.0,"ss":30.0,"used":true,"gnssid":0,"svid":32},{"PRN":5,"el":3.0,"az":200.0,"ss":0.0,"used":false,"gnssid":0,"svid":5}]}`
	skyDOP  = `{"class":"SKY","device":"/dev/ttyAMA0","hdop":0.92}`
	devices = `{"class":"DEVICES","devices":[{"class":"DEVICE","path":"/dev/ttyAMA0","driver":"MTK-3301"}]}`
)

func TestApply(t *testing.T) {
	var s State
	now := time.Date(2026, 12, 18, 10, 26, 28, 0, time.UTC)
	for _, l := range []string{devices, tpv, skyFull, skyDOP} {
		if err := s.Apply([]byte(l), now); err != nil {
			t.Fatal(err)
		}
	}
	if s.Mode != Mode3D || s.Driver != "MTK-3301" || s.EPH != 4.37 {
		t.Errorf("state %+v", s)
	}
	if len(s.Satellites) != 3 || s.Used() != 2 {
		t.Errorf("a SKY report without satellites must keep the sky view: %d seen, %d used", len(s.Satellites), s.Used())
	}
	if !s.FixTime.Equal(time.Date(2026, 12, 18, 10, 26, 27, 0, time.UTC)) {
		t.Errorf("fix time %v", s.FixTime)
	}
	if err := s.Apply([]byte("{not json"), now); err == nil {
		t.Error("bad JSON should be an error")
	}
}

func TestFixModeAges(t *testing.T) {
	now := time.Now()
	s := State{Connected: true, Mode: Mode3D, FixSeen: now.Add(-5 * time.Second)}
	if s.FixMode(now, 10*time.Second) != Mode3D {
		t.Error("a fresh fix is the fix")
	}
	if s.FixMode(now.Add(10*time.Second), 10*time.Second) != ModeNoFix {
		t.Error("a stale fix is no fix")
	}
	s.Connected = false
	if s.FixMode(now, 10*time.Second) != ModeNoFix {
		t.Error("no gpsd is no fix")
	}
}

// The follower sends gpsd only the watch request.
func TestFollowerSendsOnlyWatch(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte(devices + "\n" + tpv + "\n" + skyFull + "\n"))
		c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		var sb strings.Builder
		r := bufio.NewReader(c)
		for {
			line, err := r.ReadString('\n')
			sb.WriteString(line)
			if err != nil {
				break
			}
		}
		got <- sb.String()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &Follower{Addr: ln.Addr().String()}
	go f.Run(ctx, t.Logf)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && f.State().Used() != 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if s := f.State(); s.Mode != Mode3D || s.Used() != 2 || !s.Connected {
		t.Fatalf("state %+v", s)
	}
	if sent := <-got; sent != watch {
		t.Fatalf("sent %q, want only %q", sent, watch)
	}
}
