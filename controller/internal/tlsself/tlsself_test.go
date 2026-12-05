package tlsself

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadCreatesKeyOnce(t *testing.T) {
	dir := t.TempDir()
	first, err := Load(dir, []string{"192.168.1.10", "ctrl.local"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, keyFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v, want mode 0600", info.Mode(), err)
	}
	if left := time.Until(first.Leaf.NotAfter); left < 9*365*24*time.Hour {
		t.Fatalf("certificate valid for %v, want 10 years", left)
	}
	again, err := Load(dir, []string{"ctrl.local", "192.168.1.10"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Leaf.Raw, first.Leaf.Raw) {
		t.Fatal("certificate made again although the hosts did not change")
	}
}

func TestLoadNewHostsKeepsPin(t *testing.T) {
	dir := t.TempDir()
	first, err := Load(dir, []string{"192.168.1.10"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Load(dir, []string{"192.168.1.10", "10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	if got := certHosts(second.Leaf); !slices.Equal(got, []string{"10.0.0.5", "192.168.1.10"}) {
		t.Fatalf("new certificate is for %v", got)
	}
	if Pin(second.Leaf) != Pin(first.Leaf) {
		t.Fatal("pin changed with the hosts")
	}
}

func TestPin(t *testing.T) {
	cert, err := Load(t.TempDir(), []string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin(cert.Leaf)
	if !regexp.MustCompile(`^([A-Z2-7]{4}-){12}[A-Z2-7]{4}$`).MatchString(pin) {
		t.Fatalf("pin %q is not 13 groups of 4 base32 characters", pin)
	}
	sum := sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo)
	if want := strings.TrimRight(base32.StdEncoding.EncodeToString(sum[:]), "="); strings.ReplaceAll(pin, "-", "") != want {
		t.Fatalf("pin %s is not the SHA-256 of the public key %s", pin, want)
	}
}
