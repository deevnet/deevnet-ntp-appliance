// Package web serves the console and its read-only API, /api/v1 (ADR-0059 §5).
//
// Every route is GET (or HEAD): nothing served changes the appliance, which is
// why neither the page nor the API needs a login. The page draws itself from
// the same API that other programs use, so the API is kept stable: a change
// that breaks it is /api/v2, beside it.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/clients"
	"github.com/deevnet/deevnet-ntp-appliance/internal/sampler"
	"github.com/deevnet/deevnet-ntp-appliance/internal/store"
)

//go:embed assets
var assets embed.FS

// Live is what the API needs from the sampler.
type Live interface {
	Latest() *sampler.Snapshot
	Live() []sampler.Sample
}

// History is what the API needs from the store.
type History interface {
	Minutes(ctx context.Context, from, to time.Time) ([]store.Minute, error)
	Events(ctx context.Context, limit int) ([]store.Event, error)
}

// Server is the console's handler.
type Server struct {
	Live       Live
	History    History
	ClientsDir string
	Version    map[string]string
	Retention  time.Duration
	Now        func() time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Handler returns the console's routes, wrapped in its headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "assets")
	files := http.FileServerFS(static)
	mux.Handle("GET /{$}", files)
	mux.Handle("GET /assets/", http.StripPrefix("/assets", files))
	mux.HandleFunc("GET /api/v1/state", s.state)
	mux.HandleFunc("GET /api/v1/series", s.series)
	mux.HandleFunc("GET /api/v1/satellites", s.satellites)
	mux.HandleFunc("GET /api/v1/clients", s.clients)
	mux.HandleFunc("GET /api/v1/events", s.events)
	mux.HandleFunc("GET /api/v1/version", s.version)
	return headers(mux)
}

func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Strict-Transport-Security", "max-age=31536000")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	snap := s.Live.Latest()
	if snap == nil {
		fail(w, http.StatusServiceUnavailable, "no reading yet")
		return
	}
	// The sky view has its own route; the state stays small.
	out := *snap
	out.GPS.Satellites = nil
	writeJSON(w, out)
}

// Ranges the series route answers, and the width of each point.
var ranges = map[string]struct {
	span, step time.Duration
}{
	"1h":  {time.Hour, 0}, // the live samples, one per reading
	"1d":  {24 * time.Hour, time.Minute},
	"30d": {30 * 24 * time.Hour, 30 * time.Minute},
}

type seriesOut struct {
	Range  string         `json:"range"`
	From   time.Time      `json:"from"`
	To     time.Time      `json:"to"`
	StepS  int            `json:"step_s"`
	Points []store.Minute `json:"points"`
}

func (s *Server) series(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("range")
	if name == "" {
		name = "1h"
	}
	rg, ok := ranges[name]
	if !ok {
		fail(w, http.StatusBadRequest, "range must be 1h, 1d or 30d")
		return
	}
	to := s.now().UTC()
	from := to.Add(-rg.span)
	out := seriesOut{Range: name, From: from, To: to, StepS: int(rg.step / time.Second), Points: []store.Minute{}}
	if rg.step == 0 {
		for _, x := range s.Live.Live() {
			if x.T.Before(from) {
				continue
			}
			out.Points = append(out.Points, pointOf(x))
		}
		writeJSON(w, out)
		return
	}
	ms, err := s.History.Minutes(r.Context(), from, to)
	if err != nil {
		fail(w, http.StatusInternalServerError, "history: "+err.Error())
		return
	}
	if rg.step > time.Minute {
		ms = store.Buckets(ms, rg.step)
	}
	if ms != nil {
		out.Points = ms
	}
	writeJSON(w, out)
}

// pointOf gives a live sample the shape of a minute, its minimum, median and
// maximum all the one value.
func pointOf(x sampler.Sample) store.Minute {
	one := func(v *float64) *store.Agg {
		if v == nil {
			return nil
		}
		return &store.Agg{Min: *v, Med: *v, Max: *v}
	}
	return store.Minute{
		T: x.T.UTC(), N: 1, Offset: one(x.Offset), Jitter: one(x.Jitter), Freq: one(x.Freq),
		Level: string(x.Level), Stratum: x.Stratum, SatsUsed: x.SatsUsed, SatsSeen: x.SatsSeen, Fix: x.Fix,
	}
}

func (s *Server) satellites(w http.ResponseWriter, r *http.Request) {
	snap := s.Live.Latest()
	if snap == nil {
		fail(w, http.StatusServiceUnavailable, "no reading yet")
		return
	}
	writeJSON(w, map[string]any{
		"t":          snap.GPS.SkySeen,
		"fix":        snap.Fix,
		"used":       snap.GPS.Used(),
		"seen":       len(snap.GPS.Satellites),
		"satellites": nonNil(snap.GPS.Satellites),
	})
}

func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

func (s *Server) clients(w http.ResponseWriter, r *http.Request) {
	rep, err := clients.Read(s.ClientsDir)
	if err != nil {
		fail(w, http.StatusInternalServerError, "clients: "+err.Error())
		return
	}
	rep.Clients = nonNil(rep.Clients)
	writeJSON(w, rep)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			fail(w, http.StatusBadRequest, "limit must be 1 to 1000")
			return
		}
		limit = n
	}
	evs, err := s.History.Events(r.Context(), limit)
	if err != nil {
		fail(w, http.StatusInternalServerError, "events: "+err.Error())
		return
	}
	writeJSON(w, map[string]any{"events": evs})
}

func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"api": "v1", "retention_s": int(s.Retention / time.Second)}
	for k, v := range s.Version {
		out[k] = v
	}
	writeJSON(w, out)
}
