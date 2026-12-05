package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		if len(tk.Code) != 8 || strings.Trim(tk.Code, codeAlphabet) != "" {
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
