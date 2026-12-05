package session

import (
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"netaccess/gateway/internal/netfw"
	"netaccess/gateway/internal/store"
)

type fakeFirewall struct {
	allowed map[netip.Addr]string // IP -> MAC
	usage   map[netip.Addr]netfw.Usage
}

func newFakeFirewall() *fakeFirewall {
	return &fakeFirewall{allowed: map[netip.Addr]string{}, usage: map[netip.Addr]netfw.Usage{}}
}

func (f *fakeFirewall) Allow(ip netip.Addr, mac net.HardwareAddr, downKbps, upKbps int) error {
	f.allowed[ip] = mac.String()
	return nil
}

func (f *fakeFirewall) Revoke(ip netip.Addr, mac net.HardwareAddr) error {
	delete(f.allowed, ip)
	return nil
}

func (f *fakeFirewall) Usage() (map[netip.Addr]netfw.Usage, error) { return f.usage, nil }

var (
	ip1  = netip.MustParseAddr("10.10.0.100")
	ip2  = netip.MustParseAddr("10.10.0.101")
	macA = mustMAC("02:00:00:00:00:0a")
	macB = mustMAC("02:00:00:00:00:0b")
)

func mustMAC(s string) net.HardwareAddr {
	mac, err := net.ParseMAC(s)
	if err != nil {
		panic(err)
	}
	return mac
}

// setup returns a manager on a fresh database and fake firewall, with a clock
// the test moves through *now.
func setup(t *testing.T) (*Manager, *store.Store, *fakeFirewall, *time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Unix(1_800_000_000, 0)
	fw := newFakeFirewall()
	m := New(st, fw)
	m.now = func() time.Time { return now }
	return m, st, fw, &now
}

func newTicket(t *testing.T, st *store.Store, minutes, dataMB int) string {
	t.Helper()
	tickets, err := st.CreateTickets(1, minutes, dataMB, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return tickets[0].Code
}

func TestLoginInvalidCode(t *testing.T) {
	m, _, fw, _ := setup(t)
	if err := m.Login("NOPE1234", ip1, macA); !errors.Is(err, ErrInvalidTicket) {
		t.Fatalf("Login = %v, want ErrInvalidTicket", err)
	}
	if len(fw.allowed) != 0 {
		t.Fatalf("allowed = %v, want none", fw.allowed)
	}
}

func TestLoginRevokedGateway(t *testing.T) {
	m, st, fw, now := setup(t)
	active, unused := newTicket(t, st, 60, 0), newTicket(t, st, 60, 0)
	if err := m.Login(active, ip1, macA); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveIdentity(store.Identity{GatewayID: "g1", ControllerURL: "wss://ctrl/v1/gateway/ws", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Revoke(*now); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{unused, active} {
		if err := m.Login(code, ip2, macB); !errors.Is(err, ErrGatewayRevoked) {
			t.Fatalf("Login(%s) on a revoked gateway = %v, want ErrGatewayRevoked", code, err)
		}
	}
	// The session that was active keeps running.
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(fw.allowed) != 1 || fw.allowed[ip1] != macA.String() {
		t.Fatalf("allowed = %v, want only %s", fw.allowed, ip1)
	}
}

func TestLoginMovesTicketToNewDevice(t *testing.T) {
	m, st, fw, _ := setup(t)
	code := newTicket(t, st, 60, 0)
	if err := m.Login(code, ip1, macA); err != nil {
		t.Fatal(err)
	}
	// Same phone after a MAC change, typing the code in lower case with a dash.
	if err := m.Login(strings.ToLower(code[:4]+"-"+code[4:]), ip2, macB); err != nil {
		t.Fatal(err)
	}
	if len(fw.allowed) != 1 || fw.allowed[ip2] != macB.String() {
		t.Fatalf("allowed = %v, want only %s", fw.allowed, ip2)
	}
	sessions, _ := st.ActiveSessions()
	if len(sessions) != 1 {
		t.Fatalf("%d active sessions, want 1", len(sessions))
	}
}

func TestTickCountsUsageAndEndsOnQuota(t *testing.T) {
	m, st, fw, _ := setup(t)
	code := newTicket(t, st, 60, 1)
	if err := m.Login(code, ip1, macA); err != nil {
		t.Fatal(err)
	}

	fw.usage[ip1] = netfw.Usage{Up: 300_000, Down: 400_000}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	ticket, _ := st.Ticket(code)
	if ticket.BytesUsed != 700_000 {
		t.Fatalf("BytesUsed = %d, want 700000", ticket.BytesUsed)
	}
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("client revoked before reaching its quota")
	}

	// Counters are cumulative; only the growth is added.
	fw.usage[ip1] = netfw.Usage{Up: 400_000, Down: 700_000}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if ticket, _ = st.Ticket(code); ticket.BytesUsed != 1_100_000 {
		t.Fatalf("BytesUsed = %d, want 1100000", ticket.BytesUsed)
	}
	if _, ok := fw.allowed[ip1]; ok {
		t.Fatal("client still allowed after using its 1 MB")
	}
	if err := m.Login(code, ip1, macA); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Login = %v, want ErrQuotaExceeded", err)
	}
}

func TestTickEndsExpiredSession(t *testing.T) {
	m, st, fw, now := setup(t)
	code := newTicket(t, st, 30, 0)
	if err := m.Login(code, ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(29 * time.Minute)
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("client revoked before its time ran out")
	}
	*now = now.Add(time.Minute)
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if _, ok := fw.allowed[ip1]; ok {
		t.Fatal("client still allowed after its time ran out")
	}
	if err := m.Login(code, ip1, macA); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("Login = %v, want ErrTicketExpired", err)
	}
}

func TestRestore(t *testing.T) {
	m, st, _, now := setup(t)
	valid := newTicket(t, st, 60, 0)
	short := newTicket(t, st, 5, 0)
	if err := m.Login(valid, ip1, macA); err != nil {
		t.Fatal(err)
	}
	if err := m.Login(short, ip2, macB); err != nil {
		t.Fatal(err)
	}

	// Restart after the short ticket ran out.
	*now = now.Add(10 * time.Minute)
	fw := newFakeFirewall()
	restarted := New(st, fw)
	restarted.now = m.now
	if err := restarted.Restore(); err != nil {
		t.Fatal(err)
	}
	if len(fw.allowed) != 1 || fw.allowed[ip1] != macA.String() {
		t.Fatalf("allowed = %v, want only %s", fw.allowed, ip1)
	}
	sessions, _ := st.ActiveSessions()
	if len(sessions) != 1 {
		t.Fatalf("%d active sessions, want 1", len(sessions))
	}
}
