package session

import (
	"context"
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
	m := New(st, fw, func() time.Time { return now })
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
	restarted := New(st, fw, m.now)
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
	m = New(st, newFakeFirewall(), func() time.Time { return *now })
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

func usageTicket(code string, minutes, idlePauseMinutes int, validUntil time.Time) protocol.Ticket {
	return protocol.Ticket{Code: code, TimeMode: protocol.TimeModeUsage, Minutes: minutes,
		IdlePauseMinutes: idlePauseMinutes, IdleThresholdKBPerMin: 20, ValidUntil: validUntil}
}

func secondsUsed(t *testing.T, st *store.Store, code string) int64 {
	t.Helper()
	ticket, err := st.Ticket(code)
	if err != nil {
		t.Fatal(err)
	}
	return ticket.SecondsUsed
}

// In usage mode, time counts only while a session is active: Pause stops it,
// and so does the gateway being off (section 4.6).
func TestUsageMode(t *testing.T) {
	m, st, fw, now := setup(t)
	validUntil := now.AddDate(0, 0, 90)
	adopt(t, st, usageTicket("USAGE234", 10, 0, validUntil))
	if err := m.Login("USAGE234", ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	m.Tick()
	*now = now.Add(10*time.Second + 500*time.Millisecond)
	if st, ok := m.Status(ip1); !ok || !st.Pausable || st.Left != 9*time.Minute+29*time.Second+500*time.Millisecond {
		t.Fatalf("status after 30.5 s: %+v, want pausable with 9m29.5s left", st)
	}
	p, err := m.Pause(ip1)
	if err != nil || p.Code != "USAGE234" || p.Left != 570*time.Second || !p.ValidUntil.Equal(validUntil) {
		t.Fatalf("Pause = %+v, %v, want 570 s left", p, err)
	}
	if _, ok := fw.allowed[ip1]; ok || secondsUsed(t, st, "USAGE234") != 30 {
		t.Fatalf("after Pause: allowed %v, %d seconds used, want none and 30", fw.allowed, secondsUsed(t, st, "USAGE234"))
	}
	if events, _ := st.Outbox(0, 10); len(events) != 2 || events[1].Session.EndReason != protocol.EndPaused || events[1].Session.Seconds != 30 {
		t.Fatalf("outbox %+v, want start and end (paused, 30 s)", events)
	}
	if _, err := m.Pause(ip1); !errors.Is(err, ErrNotPausable) {
		t.Fatalf("Pause without a session = %v, want ErrNotPausable", err)
	}

	// The pause does not count.
	*now = now.Add(time.Minute)
	if p, ok := m.Resumable("USAGE234"); !ok || p.Left != 570*time.Second {
		t.Fatalf("Resumable after a minute of pause = %+v, %v, want 570 s left", p, ok)
	}
	if err := m.Login("USAGE234", ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	m.Tick()

	// Nor does the time the gateway is off: a last Tick at its stop, then
	// counting goes on from Restore.
	*now = now.Add(5 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Run(ctx, time.Hour)
	if got := secondsUsed(t, st, "USAGE234"); got != 55 {
		t.Fatalf("%d seconds used at the stop, want 55", got)
	}
	*now = now.Add(time.Minute)
	m = New(st, fw, func() time.Time { return *now })
	if err := m.Restore(); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(10 * time.Second)
	m.Tick()
	if got := secondsUsed(t, st, "USAGE234"); got != 65 {
		t.Fatalf("%d seconds used 10 s after the restart, want 65", got)
	}
}

// A ticket in usage mode ends when its time is used, pauses included.
func TestUsageModeExpires(t *testing.T) {
	m, st, fw, now := setup(t)
	adopt(t, st, usageTicket("USAGE234", 1, 0, now.AddDate(0, 0, 90)))
	m.Login("USAGE234", ip1, macA)
	*now = now.Add(30 * time.Second)
	if _, err := m.Pause(ip1); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	if err := m.Login("USAGE234", ip1, macA); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(20 * time.Second)
	m.Tick()
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("session ended after 50 s of a minute")
	}
	*now = now.Add(10 * time.Second)
	m.Tick()
	if _, ok := fw.allowed[ip1]; ok {
		t.Fatal("session still active after 60 s of a minute")
	}
	if err := m.Login("USAGE234", ip1, macA); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("Login = %v, want ErrTicketExpired", err)
	}
	if _, ok := m.Resumable("USAGE234"); ok {
		t.Fatal("an expired ticket is resumable")
	}
}

// The time used on the other gateways of the site counts (section 4.6).
func TestUsageModeElsewhere(t *testing.T) {
	m, st, fw, now := setup(t)
	ticket := usageTicket("USAGE234", 10, 0, now.AddDate(0, 0, 90))
	ticket.SecondsElsewhere = 540
	adopt(t, st, ticket)
	if p, ok := m.Resumable("USAGE234"); !ok || p.Left != time.Minute {
		t.Fatalf("Resumable = %+v, %v, want a minute left", p, ok)
	}
	m.Login("USAGE234", ip1, macA)
	if st, _ := m.Status(ip1); st.Left != time.Minute {
		t.Fatalf("status %+v, want a minute left", st)
	}
	*now = now.Add(time.Minute)
	m.Tick()
	if _, ok := fw.allowed[ip1]; ok {
		t.Fatal("session still active after the minute left")
	}
}

// Continuous mode has no pause.
func TestPauseContinuous(t *testing.T) {
	m, st, fw, now := setup(t)
	adopt(t, st, controllerTicket("KLTCSWDC", now.AddDate(0, 0, 90)))
	m.Login("KLTCSWDC", ip1, macA)
	if st, _ := m.Status(ip1); st.Pausable || st.Left != time.Hour {
		t.Fatalf("status %+v, want not pausable with an hour left", st)
	}
	if _, err := m.Pause(ip1); !errors.Is(err, ErrNotPausable) {
		t.Fatalf("Pause = %v, want ErrNotPausable", err)
	}
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("Pause ended a continuous session")
	}
	if _, ok := m.Resumable("KLTCSWDC"); ok {
		t.Fatal("a continuous ticket is resumable")
	}
}

// A session in usage mode pauses after idle_pause_minutes minutes in a row
// with less than idle_threshold_kb_per_min KB (section 4.6).
func TestIdlePause(t *testing.T) {
	for _, c := range []struct {
		name          string
		idle          int
		bytesPerTick  uint64 // every 10 s
		mode          string
		wantEndedFrom time.Duration // 0: still active after 3 minutes
	}{
		{"no traffic", 1, 0, protocol.TimeModeUsage, 60 * time.Second},
		{"5 KB a minute", 1, 850, protocol.TimeModeUsage, 60 * time.Second},
		{"100 KB a minute", 1, 17_000, protocol.TimeModeUsage, 0},
		{"2 idle minutes", 2, 850, protocol.TimeModeUsage, 120 * time.Second},
		{"idle_pause_minutes 0", 0, 0, protocol.TimeModeUsage, 0},
		{"continuous", 1, 0, protocol.TimeModeContinuous, 0},
	} {
		m, st, fw, now := setup(t)
		ticket := usageTicket("USAGE234", 60, c.idle, now.AddDate(0, 0, 90))
		ticket.TimeMode = c.mode
		adopt(t, st, ticket)
		m.Login("USAGE234", ip1, macA)
		start := *now
		var ended time.Duration
		for range 18 {
			*now = now.Add(10 * time.Second)
			u := fw.usage[ip1]
			u.Down += c.bytesPerTick
			fw.usage[ip1] = u
			m.Tick()
			if _, ok := fw.allowed[ip1]; !ok {
				ended = now.Sub(start)
				break
			}
		}
		if ended != c.wantEndedFrom {
			t.Errorf("%s: session ended after %v, want %v (0: never)", c.name, ended, c.wantEndedFrom)
		}
		if events, _ := st.Outbox(0, 10); c.wantEndedFrom > 0 && (len(events) != 2 || events[1].Session.EndReason != protocol.EndIdle) {
			t.Errorf("%s: outbox %+v, want an end with idle", c.name, events)
		}
	}
}

// A session in usage mode runs on past valid_until; once paused, its ticket
// cannot open another one (section 4.7).
func TestPausePastValidUntil(t *testing.T) {
	m, st, fw, now := setup(t)
	adopt(t, st, usageTicket("USAGE234", 10, 0, now.Add(time.Minute)))
	m.Login("USAGE234", ip1, macA)
	*now = now.Add(2 * time.Minute)
	m.Tick()
	if _, ok := fw.allowed[ip1]; !ok {
		t.Fatal("session ended at valid_until")
	}
	p, err := m.Pause(ip1)
	if err != nil || !errors.Is(p.Refusal, ErrTicketNotValid) || p.Left != 8*time.Minute {
		t.Fatalf("Pause = %+v, %v, want 8 minutes left and ErrTicketNotValid", p, err)
	}
	if err := m.Login("USAGE234", ip1, macA); !errors.Is(err, ErrTicketNotValid) {
		t.Fatalf("Login after the pause = %v, want ErrTicketNotValid", err)
	}
}
