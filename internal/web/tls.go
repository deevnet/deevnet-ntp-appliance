package web

import (
	"crypto/tls"
	"fmt"
	"os"
	"sync"
	"time"
)

// CertLoader serves the certificate at a fixed path and picks up a renewed one
// without a restart: certs.yml replaces the files, and the next handshake
// after either file changes loads them again (ADR-0059 §6).
type CertLoader struct {
	CertFile, KeyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	certMod time.Time
	keyMod  time.Time
}

// Load reads the pair now. The console calls it before serving: without a
// certificate it does not start.
func (l *CertLoader) Load() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loadLocked()
}

func (l *CertLoader) loadLocked() error {
	ci, err := os.Stat(l.CertFile)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	ki, err := os.Stat(l.KeyFile)
	if err != nil {
		return fmt.Errorf("certificate key: %w", err)
	}
	if l.cert != nil && ci.ModTime().Equal(l.certMod) && ki.ModTime().Equal(l.keyMod) {
		return nil
	}
	c, err := tls.LoadX509KeyPair(l.CertFile, l.KeyFile)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	l.cert, l.certMod, l.keyMod = &c, ci.ModTime(), ki.ModTime()
	return nil
}

// GetCertificate is for tls.Config. If a renewed pair cannot be read (caught
// half written, say), the one already loaded is kept.
func (l *CertLoader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.loadLocked(); err != nil && l.cert == nil {
		return nil, err
	}
	return l.cert, nil
}

// TLSConfig is the console's TLS: 1.2 and up, Go's default suites.
func (l *CertLoader) TLSConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: l.GetCertificate}
}
