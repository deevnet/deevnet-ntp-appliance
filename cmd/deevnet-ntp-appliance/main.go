// Command deevnet-ntp-appliance is the GPS time server's console: it samples
// chronyd and gpsd, keeps 30 days of history on the card, and serves a
// read-only HTTPS page and API on the LAN (ADR-0059).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/deevnet/deevnet-ntp-appliance/internal/chrony"
	"github.com/deevnet/deevnet-ntp-appliance/internal/gpsd"
	"github.com/deevnet/deevnet-ntp-appliance/internal/health"
	"github.com/deevnet/deevnet-ntp-appliance/internal/pps"
	"github.com/deevnet/deevnet-ntp-appliance/internal/sampler"
	"github.com/deevnet/deevnet-ntp-appliance/internal/store"
	"github.com/deevnet/deevnet-ntp-appliance/internal/version"
	"github.com/deevnet/deevnet-ntp-appliance/internal/web"
)

func main() {
	if err := run(); err != nil {
		log.Printf("deevnet-ntp-appliance: %v", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		listen     = flag.String("listen", ":443", "address to serve HTTPS on")
		certFile   = flag.String("cert", "/etc/deevnet-ntp-appliance/tls/cert.pem", "the site certificate, with its chain")
		keyFile    = flag.String("key", "/etc/deevnet-ntp-appliance/tls/key.pem", "the certificate's key")
		dbPath     = flag.String("db", "/var/lib/deevnet-ntp-appliance/history.db", "the history database")
		chronyAddr = flag.String("chrony", "127.0.0.1:323", "chronyd's command port")
		gpsdAddr   = flag.String("gpsd", "127.0.0.1:2947", "gpsd")
		clientsDir = flag.String("clients-dir", "/run/deevnet-ntp-appliance", "where the root timer writes the client list")
		pulse      = flag.String("pulse", "PPS", "the name chronyd gives the pulse's reference clock")
		nmea       = flag.String("nmea", "NMEA", "the name chronyd gives the NMEA reference clock gpsd feeds; empty to skip checking that feed")
		ppsAssert  = flag.String("pps-assert", pps.DefaultPath, "the kernel's assert record for the pulse's input, to count its edges; empty to skip")
		interval   = flag.Duration("interval", 16*time.Second, "time between readings")
		flushEvery = flag.Duration("flush", 5*time.Minute, "time between writes to the card")
		retention  = flag.Duration("retention", 30*24*time.Hour, "how long history is kept")
		showVer    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()
	if *showVer {
		fmt.Printf("deevnet-ntp-appliance %s (%s, %s)\n", version.Version, version.Commit, version.Built)
		return nil
	}

	// No certificate, no console: never plain HTTP, never self-signed
	// (ADR-0059 §6). NTP does not depend on this program.
	certs := &web.CertLoader{CertFile: *certFile, KeyFile: *keyFile}
	if err := certs.Load(); err != nil {
		return fmt.Errorf("%w: the console does not start without its site certificate (run certs.yml)", err)
	}

	st, err := store.Open(*dbPath, *retention)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	gps := &gpsd.Follower{Addr: *gpsdAddr}
	go gps.Run(ctx, log.Printf)

	var pulseRate func(time.Time) (float64, bool, error)
	if *ppsAssert != "" {
		pulseRate = (&pps.Counter{Path: *ppsAssert}).Rate
	}
	smp := sampler.New(sampler.Config{
		Interval:   *interval,
		FlushEvery: *flushEvery,
		Live:       time.Hour,
		FixMaxAge:  10 * time.Second,
		PulseName:  *pulse,
		NMEAName:   *nmea,
		Thresholds: health.Default,
		Version:    version.Version,
		PulseRate:  pulseRate,
	}, chrony.Reader{Addr: *chronyAddr}, gps, st, log.Printf)
	done := make(chan struct{})
	go func() {
		smp.Run(ctx)
		close(done)
	}()

	srv := &http.Server{
		Addr: *listen,
		Handler: (&web.Server{
			Live:       smp,
			History:    st,
			ClientsDir: *clientsDir,
			Retention:  *retention,
			Version:    map[string]string{"version": version.Version, "commit": version.Commit, "built": version.Built},
		}).Handler(),
		TLSConfig:         certs.TLSConfig(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServeTLS("", "") }()
	log.Printf("deevnet-ntp-appliance %s serving %s", version.Version, *listen)

	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			stop()
			<-done
			st.Close(time.Now())
			return err
		}
	}
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	<-done
	return st.Close(time.Now())
}
