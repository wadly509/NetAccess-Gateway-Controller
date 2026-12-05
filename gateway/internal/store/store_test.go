package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netaccess/protocol"
)

func TestTicketCodes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tickets, err := st.CreateTickets(50, 60, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tk := range tickets {
		if len(tk.Code) != 8 || strings.Trim(tk.Code, protocol.CodeAlphabet) != "" {
			t.Errorf("bad code %q", tk.Code)
		}
		if seen[tk.Code] {
			t.Errorf("duplicate code %q", tk.Code)
		}
		seen[tk.Code] = true
	}
	if _, err := st.Ticket("MISSING1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Ticket(missing) = %v, want ErrNotFound", err)
	}
}

func TestTicketClockStartsAtFirstSession(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tickets, _ := st.CreateTickets(1, 60, 0, 0, 0)
	code := tickets[0].Code
	first := time.Unix(1_800_000_000, 0)
	for _, at := range []time.Time{first, first.Add(time.Hour / 2)} {
		if _, err := st.StartSession(Session{TicketCode: code, MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	tk, _ := st.Ticket(code)
	if !tk.ActivatedAt.Equal(first) {
		t.Errorf("ActivatedAt = %v, want %v", tk.ActivatedAt, first)
	}
	if want := first.Add(time.Hour); !tk.ExpiresAt().Equal(want) {
		t.Errorf("ExpiresAt = %v, want %v", tk.ExpiresAt(), want)
	}
}

func TestIdentity(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Identity(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Identity before adoption = %v, want ErrNotFound", err)
	}
	if revoked, err := st.Revoked(); revoked || err != nil {
		t.Fatalf("Revoked before adoption = %v, %v", revoked, err)
	}
	first := Identity{GatewayID: "g1", ControllerURL: "wss://192.168.1.10/v1/gateway/ws", Token: "t1", Pin: "PIN1"}
	if err := st.SaveIdentity(first); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Identity(); got != first || err != nil {
		t.Fatalf("Identity = %+v, %v, want %+v", got, err, first)
	}

	at := time.Unix(1_800_000_000, 0)
	if err := st.Revoke(at); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Identity()
	if revoked, _ := st.Revoked(); !revoked || got.Token != "" || !got.RevokedAt.Equal(at) || got.GatewayID != "g1" {
		t.Fatalf("after Revoke: %+v, revoked %v", got, revoked)
	}

	// Adopting again replaces the revoked identity.
	second := Identity{GatewayID: "g2", ControllerURL: "wss://ctrl.example.com/v1/gateway/ws", Token: "t2"}
	if err := st.SaveIdentity(second); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Identity(); got != second {
		t.Fatalf("Identity after a new adoption = %+v, want %+v", got, second)
	}
	if revoked, _ := st.Revoked(); revoked {
		t.Fatal("still revoked after a new adoption")
	}
}
