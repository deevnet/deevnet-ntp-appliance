package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writePair writes a throwaway self-signed pair, for the loader only: the
// console itself never makes or serves one.
func writePair(t *testing.T, dir, cn string, mod time.Time) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{cn}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	cert, keyf := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(keyf, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	os.Chtimes(cert, mod, mod)
	os.Chtimes(keyf, mod, mod)
}

func TestNoCertificateNoConsole(t *testing.T) {
	l := &CertLoader{CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"}
	if err := l.Load(); err == nil {
		t.Fatal("a missing certificate must stop the console")
	}
}

func TestRenewedCertificateIsPickedUp(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, "one.example", time.Now().Add(-time.Minute))
	l := &CertLoader{CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
	if err := l.Load(); err != nil {
		t.Fatal(err)
	}
	c1, _ := l.GetCertificate(nil)
	writePair(t, dir, "two.example", time.Now())
	c2, _ := l.GetCertificate(nil)
	x, _ := x509.ParseCertificate(c2.Certificate[0])
	if c1 == c2 || x.Subject.CommonName != "two.example" {
		t.Fatalf("renewal not picked up: %s", x.Subject.CommonName)
	}
	// A half-written renewal keeps the one already served.
	os.WriteFile(filepath.Join(dir, "cert.pem"), []byte("partial"), 0o644)
	os.Chtimes(filepath.Join(dir, "cert.pem"), time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	c3, err := l.GetCertificate(nil)
	if err != nil || c3 != c2 {
		t.Fatalf("kept certificate: %v", err)
	}
}
