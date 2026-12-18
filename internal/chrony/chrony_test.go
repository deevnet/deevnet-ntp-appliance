package chrony

import (
	"net"
	"testing"

	fb "github.com/facebook/time/ntp/chrony"
)

func TestRefclockNamedByRefid(t *testing.T) {
	ip := fb.IPAddr{Family: fb.IPAddrUnspec}
	copy(ip.IP[:], []byte{'P', 'P', 'S', 0})
	src := sourceFrom(fb.SourceData{IPAddr: &ip, Mode: fb.SourceModeRef, State: fb.SourceStateSync, Reachability: 0o377})
	if src.Name != "PPS" || !src.Refclock || !src.Selected || src.State != "* selected" {
		t.Fatalf("%+v", src)
	}
}

func TestServerNamedByAddress(t *testing.T) {
	ip := fb.IPAddr{Family: fb.IPAddrInet4}
	copy(ip.IP[:], net.ParseIP("192.0.2.1").To4())
	src := sourceFrom(fb.SourceData{IPAddr: &ip, Mode: fb.SourceModeClient, State: fb.SourceStateCandidate})
	if src.Name != "192.0.2.1" || src.Refclock || src.Selected || src.State != "+ combined" {
		t.Fatalf("%+v", src)
	}
}

func TestTracking(t *testing.T) {
	tr := trackingFrom(fb.Tracking{RefID: 0x50505300, Stratum: 1, LeapStatus: 0, FreqPPM: 1.9})
	if tr.RefName != "PPS" || !tr.Synced || tr.Stratum != 1 {
		t.Fatalf("%+v", tr)
	}
	tr = trackingFrom(fb.Tracking{RefID: 0x81060F1C, IPAddr: net.ParseIP("129.6.15.28"), Stratum: 2})
	if tr.RefName != "129.6.15.28" {
		t.Fatalf("a server is named by its address: %+v", tr)
	}
	if trackingFrom(fb.Tracking{LeapStatus: LeapUnsynchronised}).Synced {
		t.Fatal("leap status 3 is unsynchronised")
	}
}
