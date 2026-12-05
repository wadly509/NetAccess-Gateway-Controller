package tlsself

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"netaccess/protocol"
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
	if protocol.Pin(second.Leaf) != protocol.Pin(first.Leaf) {
		t.Fatal("pin changed with the hosts")
	}
}
