package protocol

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base32"
	"math/big"
	"regexp"
	"strings"
	"testing"
)

func TestPin(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin(cert)
	if !regexp.MustCompile(`^([A-Z2-7]{4}-){12}[A-Z2-7]{4}$`).MatchString(pin) {
		t.Fatalf("pin %q is not 13 groups of 4 base32 characters", pin)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if want := strings.TrimRight(base32.StdEncoding.EncodeToString(sum[:]), "="); strings.ReplaceAll(pin, "-", "") != want {
		t.Fatalf("pin %s is not the SHA-256 of the public key %s", pin, want)
	}

	for _, typed := range []string{pin, strings.ToLower(pin), strings.ReplaceAll(pin, "-", ""), strings.ReplaceAll(pin, "-", " ")} {
		if got, err := ParsePin(typed); got != pin || err != nil {
			t.Errorf("ParsePin(%q) = %q, %v, want %q", typed, got, err, pin)
		}
	}
	for _, bad := range []string{"", pin[:len(pin)-1], pin + "A", strings.Replace(pin, pin[:1], "1", 1)} {
		if got, err := ParsePin(bad); err == nil {
			t.Errorf("ParsePin(%q) = %q, want an error", bad, got)
		}
	}
}

func TestNewCode(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		code := NewCode(8)
		if len(code) != 8 || strings.Trim(code, CodeAlphabet) != "" {
			t.Fatalf("bad code %q", code)
		}
		if seen[code] {
			t.Fatalf("duplicate code %q", code)
		}
		seen[code] = true
	}
}
