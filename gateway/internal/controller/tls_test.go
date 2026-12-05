package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"netaccess/protocol"
)

// newCert returns a self-signed certificate for ctrl.invalid, valid from
// notBefore to notAfter.
func newCert(t *testing.T, notBefore, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "ctrl.invalid"},
		DNSNames:     []string{"ctrl.invalid"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// serveTLS starts an HTTPS server with cert, reached at 127.0.0.1.
func serveTLS(t *testing.T, cert tls.Certificate, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func get(srv *httptest.Server, pin string) error {
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: TLSConfig(pin, time.Now)}}
	resp, err := client.Get(srv.URL)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// With a pin, only the key counts: a certificate outside its dates, for
// another name than the address, is accepted.
func TestPinIgnoresDatesAndName(t *testing.T) {
	now := time.Now()
	for name, cert := range map[string]tls.Certificate{
		"expired":   newCert(t, now.AddDate(-2, 0, 0), now.AddDate(-1, 0, 0)),
		"in future": newCert(t, now.AddDate(1, 0, 0), now.AddDate(11, 0, 0)),
	} {
		srv := serveTLS(t, cert, http.NotFoundHandler())
		if err := get(srv, protocol.Pin(cert.Leaf)); err != nil {
			t.Errorf("%s certificate with the right pin: %v", name, err)
		}
	}
}

func TestPinMismatch(t *testing.T) {
	now := time.Now()
	cert, other := newCert(t, now.Add(-time.Hour), now.AddDate(10, 0, 0)), newCert(t, now.Add(-time.Hour), now.AddDate(10, 0, 0))
	srv := serveTLS(t, cert, http.NotFoundHandler())
	err := get(srv, protocol.Pin(other.Leaf))
	var pinErr *PinError
	if !errors.As(err, &pinErr) || pinErr.Got != protocol.Pin(cert.Leaf) || pinErr.Want != protocol.Pin(other.Leaf) {
		t.Fatalf("wrong pin: %v, want a PinError", err)
	}
	// Without a pin, the system's authorities do not know the certificate.
	if err := get(srv, ""); err == nil {
		t.Fatal("self-signed certificate accepted without a pin")
	}
}
