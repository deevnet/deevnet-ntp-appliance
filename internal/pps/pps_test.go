package pps

import (
	"errors"
	"testing"
	"time"
)

func TestParseAssert(t *testing.T) {
	n, err := ParseAssert([]byte("1797609672.999984860#9090\n"))
	if err != nil || n != 9090 {
		t.Fatalf("%d %v", n, err)
	}
	for _, bad := range []string{"", "1797609672.999984860", "1.2#x"} {
		if _, err := ParseAssert([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestRate(t *testing.T) {
	recs := []string{"1.0#100", "17.0#116", "33.0#1100", "49.0#1100", "1.0#3"}
	i := 0
	c := &Counter{Read: func() ([]byte, error) { b := []byte(recs[i]); i++; return b, nil }}
	t0 := time.Unix(1000, 0)
	if _, ok, _ := c.Rate(t0); ok {
		t.Fatal("first read has no rate")
	}
	for k, want := range []float64{1, 61.5, 0} { // a pulse, hum, nothing
		r, ok, err := c.Rate(t0.Add(time.Duration(k+1) * 16 * time.Second))
		if !ok || err != nil || r != want {
			t.Errorf("step %d: rate %v ok %v err %v, want %v", k, r, ok, err, want)
		}
	}
	if _, ok, _ := c.Rate(t0.Add(64 * time.Second)); ok {
		t.Error("a sequence going backwards gives no rate")
	}
	c.Read = func() ([]byte, error) { return nil, errors.New("gone") }
	if _, ok, err := c.Rate(t0.Add(80 * time.Second)); ok || err == nil {
		t.Error("a read error gives no rate")
	}
}
