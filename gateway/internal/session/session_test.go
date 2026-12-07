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
	"netaccess/protocol"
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

// adopt makes the gateway adopt a controller, which sends it tickets.
func adopt(t *testing.T, st *store.Store, tickets ...protocol.Ticket) {
	t.Helper()
	if _, err := st.Adopt(store.Identity{GatewayID: "g1", ControllerURL: "wss://ctrl/v1/gateway/ws", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTickets(tickets, int64(len(tickets))); err != nil {
		t.Fatal(err)
	}
}

func controllerTicket(code string, validUntil time.Time) protocol.Ticket {
	return protocol.Ticket{Code: code, TimeMode: protocol.TimeModeContinuous, Minutes: 60, ValidUntil: validUntil}
}

func TestLoginRevokedGateway(t *testing.T) {
	m, st, fw, now := setup(t)
	active, unused := "ACTIVE23", "UNUSED23"
	adopt(t, st, controllerTicket(active, now.AddDate(0, 0, 90)), controllerTicket(unused, now.AddDate(0, 0, 90)))
	if err := m.Login(active, ip1, macA); err != nil {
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

func TestLoginRefusedTickets(t *testing.T) {
	m, st, fw, now := setup(t)
	revoked := controllerTicket("REVOKED2", now.AddDate(0, 0, 90))
	revoked.Revoked = true
	adopt(t, st, revoked, controllerTicket("PASTDATE", *now))
	for code, want := range map[string]error{"REVOKED2": ErrTicketRevoked, "PASTDATE": ErrTicketNotValid} {
		if err := m.Login(code, ip1, macA); !errors.Is(err, want) {
			t.Errorf("Login(%s) = %v, want %v", code, err, want)
		}
	}
	if len(fw.allowed) != 0 {
		t.Fatalf("allowed = %v, want none", fw.allowed)
	}
}

// The controller revokes a ticket in use: the next Tick ends its session.
func TestTickEndsRevokedSession(t *testing.T) {
	m, st, fw, now := setup(t)
	ticket := controllerTicket("KLTCSWDC", now.AddDate(0, 0, 90))
	adopt(t, st, ticket)
	if err := m.Login(ticket.Code, ip1, macA); err != nil {
		t.Fatal(err)
	}
	ticket.Revoked = true
	if err := st.SaveTickets([]protocol.Ticket{ticket}, 2); err != nil {
		t.Fatal(err)
	}
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if len(fw.allowed) != 0 {
		t.Fatalf("allowed = %v after the ticket was revoked", fw.allowed)
	}
	if err := m.Login(ticket.Code, ip1, macA); !errors.Is(err, ErrTicketRevoked) {
		t.Fatalf("Login = %v, want ErrTicketRevoked", err)
	}
}

// A session that started before valid_until runs its full time (section 4.7).
func TestSessionOutlivesValidUntil(t *testing.T) {
	m, st, fw, now := setup(t)
	adopt(t, st, controllerTicket("KLTCSWDC", now.Add(time.Minute)))
	if err := m.Login("KLTCSWDC", ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(30 * time.Minute)
	if err := m.Tick(); err != nil {
		t.Fatal(err)
	}
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("session ended at valid_until")
	}
	// Logging in again on another device moves the ticket, which is in use.
	if err := m.Login("KLTCSWDC", ip2, macB); err != nil {
		t.Fatalf("Login past valid_until of a ticket in use: %v", err)
	}
}

// Connected seconds go into the session at each Tick, and into its end
// report. The time the gateway was off does not count.
func TestSessionSeconds(t *testing.T) {
	m, st, _, now := setup(t)
	adopt(t, st, controllerTicket("KLTCSWDC", now.Add(24*time.Hour)))
	if err := m.Login("KLTCSWDC", ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(25*time.Second + 600*time.Millisecond)
	m.Tick()
	*now = now.Add(10 * time.Second)
	m.Tick()
	if sessions, _ := st.ActiveSessions(); len(sessions) != 1 || sessions[0].Seconds != 35 {
		t.Fatalf("sessions after 35.6 s: %+v, want 35 seconds", sessions)
	}

	// Off for 10 minutes: the restored session counts from Restore.
	m = New(st, newFakeFirewall())
	m.now = func() time.Time { return *now }
	*now = now.Add(10 * time.Minute)
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(4*time.Second + 500*time.Millisecond)
	if err := m.Login("KLTCSWDC", ip2, macB); err != nil { // ends the first session: replaced
		t.Fatal(err)
	}
	events, err := st.Outbox(0, 10)
	if err != nil || len(events) != 3 {
		t.Fatalf("outbox: %+v, %v, want start, end and start", events, err)
	}
	if end := events[1].Session; events[1].Event != protocol.EventEnd || end.EndReason != "replaced" || end.Seconds != 39 {
		t.Fatalf("end report %+v, want replaced after 39 seconds", events[1])
	}
}
