package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/gpsd"
	"github.com/deevnet/deevnet-ntp-appliance/internal/health"
	"github.com/deevnet/deevnet-ntp-appliance/internal/sampler"
	"github.com/deevnet/deevnet-ntp-appliance/internal/store"
)

type fakeLive struct{ snap *sampler.Snapshot }

func (f fakeLive) Latest() *sampler.Snapshot { return f.snap }
func (f fakeLive) Live() []sampler.Sample {
	v := 1e-7
	return []sampler.Sample{{T: now.Add(-2 * time.Hour), Offset: &v}, {T: now.Add(-time.Minute), Offset: &v, Level: health.Green}}
}

type fakeHistory struct{}

func (fakeHistory) Minutes(_ context.Context, from, to time.Time) ([]store.Minute, error) {
	var ms []store.Minute
	for t := from.Truncate(time.Minute); t.Before(to); t = t.Add(time.Minute) {
		ms = append(ms, store.Minute{T: t, N: 4, Offset: &store.Agg{Min: 1, Med: 2, Max: 3}, Level: "green"})
	}
	return ms, nil
}
func (fakeHistory) Events(context.Context, int) ([]store.Event, error) {
	return []store.Event{{T: now, Kind: "started"}}, nil
}

var now = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func server(snap *sampler.Snapshot) http.Handler {
	return (&Server{Live: fakeLive{snap}, History: fakeHistory{}, ClientsDir: "/nonexistent", Retention: 30 * 24 * time.Hour,
		Version: map[string]string{"version": "v0.0.0-test"}, Now: func() time.Time { return now }}).Handler()
}

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(method, path, nil))
	return rr
}

func snapshot() *sampler.Snapshot {
	return &sampler.Snapshot{T: now, Health: health.Result{Level: health.Green}, Fix: 3,
		GPS: gpsd.State{Connected: true, Mode: 3, Satellites: []gpsd.Satellite{{PRN: 10, Used: true}}}}
}

func TestReadOnly(t *testing.T) {
	h := server(snapshot())
	for _, p := range []string{"/", "/api/v1/state", "/api/v1/series", "/api/v1/events"} {
		for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
			if rr := get(t, h, m, p); rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: %d, want 405", m, p, rr.Code)
			}
		}
	}
}

func TestPageAndHeaders(t *testing.T) {
	rr := get(t, server(snapshot()), "GET", "/")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "NTP Appliance") {
		t.Fatalf("page: %d", rr.Code)
	}
	csp := rr.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP %q", csp)
	}
	for _, p := range []string{"/assets/app.js", "/assets/style.css"} {
		if rr := get(t, server(snapshot()), "GET", p); rr.Code != 200 {
			t.Errorf("%s: %d", p, rr.Code)
		}
	}
}

func TestStateBeforeFirstReading(t *testing.T) {
	if rr := get(t, server(nil), "GET", "/api/v1/state"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rr.Code)
	}
}

func TestStateLeavesSkyOut(t *testing.T) {
	rr := get(t, server(snapshot()), "GET", "/api/v1/state")
	var out sampler.Snapshot
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Health.Level != health.Green || len(out.GPS.Satellites) != 0 {
		t.Fatalf("%+v", out)
	}
	if strings.Contains(rr.Body.String(), `"lat"`) || strings.Contains(rr.Body.String(), `"lon"`) {
		t.Fatal("the API never carries a position")
	}
}

func TestSeries(t *testing.T) {
	h := server(snapshot())
	decode := func(rng string) seriesOut {
		rr := get(t, h, "GET", "/api/v1/series?range="+rng)
		if rr.Code != 200 {
			t.Fatalf("%s: %d", rng, rr.Code)
		}
		var s seriesOut
		json.Unmarshal(rr.Body.Bytes(), &s)
		return s
	}
	if s := decode("1h"); len(s.Points) != 1 || s.StepS != 0 {
		t.Errorf("1h: live samples within the hour only: %d points", len(s.Points))
	}
	if s := decode("1d"); len(s.Points) != 1440 || s.StepS != 60 {
		t.Errorf("1d: %d points, step %d", len(s.Points), s.StepS)
	}
	if s := decode("30d"); len(s.Points) != 1440 || s.StepS != 1800 {
		t.Errorf("30d: %d points, step %d", len(s.Points), s.StepS)
	}
	if rr := get(t, h, "GET", "/api/v1/series?range=7y"); rr.Code != 400 {
		t.Errorf("bad range: %d", rr.Code)
	}
}

func TestClientsBeforeTimer(t *testing.T) {
	rr := get(t, server(snapshot()), "GET", "/api/v1/clients")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"clients":[]`) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestEventsAndVersion(t *testing.T) {
	h := server(snapshot())
	if rr := get(t, h, "GET", "/api/v1/events?limit=0"); rr.Code != 400 {
		t.Errorf("limit 0: %d", rr.Code)
	}
	if rr := get(t, h, "GET", "/api/v1/events"); rr.Code != 200 || !strings.Contains(rr.Body.String(), "started") {
		t.Errorf("events: %d", rr.Code)
	}
	rr := get(t, h, "GET", "/api/v1/version")
	if !strings.Contains(rr.Body.String(), `"api":"v1"`) || !strings.Contains(rr.Body.String(), `"retention_s":2592000`) {
		t.Errorf("version: %s", rr.Body)
	}
}
