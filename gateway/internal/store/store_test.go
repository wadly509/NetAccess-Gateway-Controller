package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"netaccess/protocol"
)

func open(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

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
	if _, err := st.Adopt(first); err != nil {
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
	if _, err := st.Adopt(second); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Identity(); got != second {
		t.Fatalf("Identity after a new adoption = %+v, want %+v", got, second)
	}
	if revoked, _ := st.Revoked(); revoked {
		t.Fatal("still revoked after a new adoption")
	}
}

var identity = Identity{GatewayID: "g1", ControllerURL: "wss://192.168.1.10/v1/gateway/ws", Token: "t1"}

// The controller becomes the only source of tickets (section 2.5).
func TestAdoptDeletesLocalTickets(t *testing.T) {
	st := open(t)
	tickets, err := st.CreateTickets(3, 60, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartSession(Session{TicketCode: tickets[0].Code, MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.Adopt(identity); n != 3 || err != nil {
		t.Fatalf("Adopt = %d, %v, want 3 tickets deleted", n, err)
	}
	if all, _ := st.Tickets(); len(all) != 0 {
		t.Fatalf("%d tickets left after adoption", len(all))
	}
	if sessions, _ := st.ActiveSessions(); len(sessions) != 0 {
		t.Fatalf("%d sessions left after adoption", len(sessions))
	}
	if _, err := st.CreateTickets(1, 60, 0, 0, 0); !errors.Is(err, ErrAdopted) {
		t.Fatalf("CreateTickets after adoption = %v, want ErrAdopted", err)
	}
	// Also once revoked: only a new adoption brings tickets back.
	st.Revoke(time.Now())
	if _, err := st.CreateTickets(1, 60, 0, 0, 0); !errors.Is(err, ErrAdopted) {
		t.Fatalf("CreateTickets after revocation = %v, want ErrAdopted", err)
	}
}

func syncTicket(code string) protocol.Ticket {
	return protocol.Ticket{Code: code, TimeMode: protocol.TimeModeContinuous, Minutes: 60, DataMB: 100,
		DownKbps: 2048, UpKbps: 512, ValidUntil: time.Unix(1_900_000_000, 0)}
}

func TestSaveTickets(t *testing.T) {
	st := open(t)
	st.Adopt(identity)
	if err := st.SaveTickets([]protocol.Ticket{syncTicket("KLTCSWDC"), syncTicket("ABCDEFGH")}, 2); err != nil {
		t.Fatal(err)
	}
	got, err := st.Ticket("KLTCSWDC")
	want := Ticket{Code: "KLTCSWDC", TimeMode: protocol.TimeModeContinuous, Minutes: 60, DataMB: 100, DownKbps: 2048, UpKbps: 512,
		ValidUntil: time.Unix(1_900_000_000, 0), CreatedAt: got.CreatedAt}
	if err != nil || got != want {
		t.Fatalf("Ticket = %+v, %v\nwant %+v", got, err, want)
	}
	if id, _ := st.Identity(); id.TicketsRev != 2 {
		t.Fatalf("tickets_rev %d, want 2", id.TicketsRev)
	}

	// A later rev keeps what this gateway counted, and the earliest first login.
	login := time.Unix(1_800_000_000, 0)
	st.StartSession(Session{TicketCode: "KLTCSWDC", MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: login})
	st.AddUsage(Session{ID: 1, TicketCode: "KLTCSWDC"}, 100, 200, 10)
	later, earlier := login.Add(time.Hour), login.Add(-time.Minute)
	update := syncTicket("KLTCSWDC")
	update.Revoked, update.ActivatedAt, update.BytesElsewhere, update.SecondsElsewhere = true, &later, 5000, 60
	other := syncTicket("ABCDEFGH")
	other.ActivatedAt = &earlier
	if err := st.SaveTickets([]protocol.Ticket{update, other}, 4); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Ticket("KLTCSWDC")
	if !got.Revoked || !got.ActivatedAt.Equal(login) || got.BytesUsed != 300 || got.BytesElsewhere != 5000 || got.SecondsElsewhere != 60 {
		t.Fatalf("after an update: %+v", got)
	}
	if got.State().BytesUsed != 5300 || got.State().Refusal(login) != protocol.EndRevoked {
		t.Fatalf("state %+v", got.State())
	}
	if got, _ := st.Ticket("ABCDEFGH"); !got.ActivatedAt.Equal(earlier) {
		t.Fatalf("first login on another gateway: activated %v, want %v", got.ActivatedAt, earlier)
	}
}

// A revoked gateway forgets the tickets no one used; a session in progress
// keeps its own (section 2.3).
func TestRevokeDeletesUnusedTickets(t *testing.T) {
	st := open(t)
	st.Adopt(identity)
	st.SaveTickets([]protocol.Ticket{syncTicket("USED2345"), syncTicket("UNUSED23")}, 2)
	st.StartSession(Session{TicketCode: "USED2345", MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: time.Now()})
	if err := st.Revoke(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Ticket("UNUSED23"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unused ticket after Revoke: %v, want ErrNotFound", err)
	}
	if _, err := st.Ticket("USED2345"); err != nil {
		t.Fatalf("ticket in use after Revoke: %v", err)
	}
}

func TestClean(t *testing.T) {
	st := open(t)
	now := time.Unix(1_800_000_000, 0)
	st.Adopt(identity)
	revoked := syncTicket("REVOKED2")
	revoked.Revoked = true
	active := syncTicket("ACTIVE23")
	active.Revoked = true // revoked during its session, which has not ended yet
	st.SaveTickets([]protocol.Ticket{syncTicket("VALID234"), revoked, active, syncTicket("OLD23456")}, 4)
	st.StartSession(Session{TicketCode: "ACTIVE23", MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: now})
	st.StartSession(Session{TicketCode: "OLD23456", MAC: "02:00:00:00:00:02", IP: "10.10.0.101", StartedAt: now})
	st.EndSession(2, now, "expired", 0)
	st.db.Exec(`UPDATE tickets SET finished_at = ?, valid_until = ? WHERE code = 'OLD23456'`,
		now.Add(-31*24*time.Hour).Unix(), now.Add(-24*time.Hour).Unix())
	st.db.Exec(`UPDATE tickets SET valid_until = ? WHERE code IN ('REVOKED2', 'ACTIVE23')`, now.Add(24*time.Hour).Unix())

	if n, err := st.Clean(now, 30*24*time.Hour); n != 1 || err != nil {
		t.Fatalf("Clean = %d, %v, want 1 ticket deleted", n, err)
	}
	if _, err := st.Ticket("OLD23456"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ticket finished 31 days ago: %v, want ErrNotFound", err)
	}
	finished := map[string]sql.NullInt64{}
	for _, code := range []string{"VALID234", "REVOKED2", "ACTIVE23"} {
		var at sql.NullInt64
		if err := st.db.QueryRow(`SELECT finished_at FROM tickets WHERE code = ?`, code).Scan(&at); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		finished[code] = at
	}
	if finished["VALID234"].Valid || finished["REVOKED2"].Int64 != now.Unix() || finished["ACTIVE23"].Int64 != now.Unix() {
		t.Fatalf("finished_at %v, want now for the revoked tickets only", finished)
	}

	// 30 days later, past their valid_until, the revoked tickets go, but not
	// while a session is active.
	if n, err := st.Clean(now.Add(30*24*time.Hour+time.Second), 30*24*time.Hour); n != 1 || err != nil {
		t.Fatalf("Clean 30 days later = %d, %v, want 1 ticket deleted", n, err)
	}
	if _, err := st.Ticket("ACTIVE23"); err != nil {
		t.Fatalf("ticket of an active session: %v", err)
	}
}

// A usage ticket whose time ran out here stays until its valid_until, even
// finished for 30 days: sent again by the controller, it must stay finished.
// After valid_until, sent again with its time here at zero, it cannot open a
// session either.
func TestCleanKeepsTicketsUntilValidUntil(t *testing.T) {
	st := open(t)
	now := time.Unix(1_800_000_000, 0)
	st.Adopt(identity)
	usage := protocol.Ticket{Code: "USAGE234", TimeMode: protocol.TimeModeUsage, Minutes: 10, ValidUntil: now.Add(60 * 24 * time.Hour)}
	st.SaveTickets([]protocol.Ticket{usage}, 1)
	st.db.Exec(`UPDATE tickets SET seconds_used = 600, activated_at = ? WHERE code = 'USAGE234'`, now.Unix())
	if _, err := st.Clean(now, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	refusal := func(at time.Time) string {
		t.Helper()
		tk, err := st.Ticket("USAGE234")
		if err != nil {
			t.Fatalf("ticket at %v: %v", at, err)
		}
		return tk.State().Refusal(at)
	}

	later := now.Add(31 * 24 * time.Hour)
	if n, err := st.Clean(later, 30*24*time.Hour); n != 0 || err != nil {
		t.Fatalf("Clean 31 days later, before valid_until = %d, %v, want nothing deleted", n, err)
	}
	st.SaveTickets([]protocol.Ticket{usage}, 2) // another gateway's report gave it a new rev
	if r := refusal(later); r != protocol.EndExpired {
		t.Fatalf("ticket sent again 31 days later: refusal %q, want %q", r, protocol.EndExpired)
	}

	after := now.Add(61 * 24 * time.Hour)
	if n, err := st.Clean(after, 30*24*time.Hour); n != 1 || err != nil {
		t.Fatalf("Clean past valid_until = %d, %v, want 1 ticket deleted", n, err)
	}
	st.SaveTickets([]protocol.Ticket{usage}, 3)
	if r := refusal(after); r != protocol.RefusedValidUntil {
		t.Fatalf("ticket sent again past its valid_until: refusal %q, want %q", r, protocol.RefusedValidUntil)
	}
}

// A database from before the controller gets the new columns, and its tickets
// keep working: they have no valid_until.
func TestMigrateOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE tickets (
		code TEXT PRIMARY KEY, minutes INTEGER NOT NULL, data_mb INTEGER NOT NULL, down_kbps INTEGER NOT NULL,
		up_kbps INTEGER NOT NULL, created_at INTEGER NOT NULL, activated_at INTEGER, bytes_used INTEGER NOT NULL DEFAULT 0);
		INSERT INTO tickets (code, minutes, data_mb, down_kbps, up_kbps, created_at) VALUES ('OLDCODE2', 60, 0, 0, 0, 1700000000)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 { // the second Open applies nothing
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		tk, err := st.Ticket("OLDCODE2")
		if err != nil || tk.TimeMode != protocol.TimeModeContinuous || !tk.ValidUntil.IsZero() || tk.State().Refusal(time.Now()) != "" {
			t.Fatalf("old ticket %+v, %v", tk, err)
		}
		st.Close()
	}
}

func TestOutbox(t *testing.T) {
	st := open(t)
	login := time.Unix(1_800_000_000, 0)
	session := Session{TicketCode: "KLTCSWDC", MAC: "02:00:00:00:00:01", IP: "10.10.0.100", StartedAt: login}

	// On its own, the gateway reports to no one.
	st.CreateTickets(1, 60, 0, 0, 0)
	tickets, _ := st.Tickets()
	st.StartSession(Session{TicketCode: tickets[0].Code, MAC: session.MAC, IP: session.IP, StartedAt: login})
	if events, err := st.Outbox(0, 10); len(events) != 0 || err != nil {
		t.Fatalf("outbox of a gateway on its own: %v, %v", events, err)
	}

	st.Adopt(identity)
	st.SaveTickets([]protocol.Ticket{syncTicket("KLTCSWDC")}, 1)
	id, err := st.StartSession(session)
	if err != nil {
		t.Fatal(err)
	}
	st.AddUsage(Session{ID: id, TicketCode: "KLTCSWDC"}, 100, 200, 30)
	if err := st.EndSession(id, login.Add(time.Minute), protocol.EndExpired, 5); err != nil {
		t.Fatal(err)
	}
	events, err := st.Outbox(0, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("outbox: %+v, %v, want 2 events", events, err)
	}
	start, end := events[0], events[1]
	uid := start.Session.ID
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(uid) {
		t.Fatalf("session id %q is not a random UUID", uid)
	}
	ended := login.Add(time.Minute)
	wantStart := protocol.SessionReport{Seq: start.Seq, Event: protocol.EventStart, Session: protocol.Session{
		ID: uid, TicketCode: "KLTCSWDC", MAC: session.MAC, IP: session.IP, StartedAt: login}}
	wantEnd := protocol.SessionReport{Seq: start.Seq + 1, Event: protocol.EventEnd, Session: protocol.Session{
		ID: uid, TicketCode: "KLTCSWDC", MAC: session.MAC, IP: session.IP, StartedAt: login, EndedAt: &ended,
		EndReason: protocol.EndExpired, Seconds: 35, BytesUp: 100, BytesDown: 200}}
	if !reflect.DeepEqual(start, wantStart) || !reflect.DeepEqual(end, wantEnd) {
		t.Fatalf("outbox:\n%+v\n%+v\nwant\n%+v\n%+v", start, end, wantStart, wantEnd)
	}

	// Acked events go, and their seqs are never given again.
	if err := st.AckOutbox(end.Seq); err != nil {
		t.Fatal(err)
	}
	st.StartSession(session)
	if events, _ := st.Outbox(0, 10); len(events) != 1 || events[0].Seq != end.Seq+1 {
		t.Fatalf("outbox after the ack: %+v, want one event with seq %d", events, end.Seq+1)
	}

	// The controller stored events up to 100: the gateway's database came
	// back from an old backup. Numbering goes on after 100.
	if err := st.ResumeOutbox(100); err != nil {
		t.Fatal(err)
	}
	st.StartSession(session)
	if events, _ := st.Outbox(0, 10); len(events) != 1 || events[0].Seq != 101 {
		t.Fatalf("outbox after resuming at 100: %+v, want one event with seq 101", events)
	}
	if err := st.ResumeOutbox(50); err != nil { // lower: changes nothing
		t.Fatal(err)
	}
	if events, _ := st.Outbox(100, 10); len(events) != 1 {
		t.Fatalf("outbox after resuming at 50: %+v", events)
	}

	// A new adoption drops the reports of the old identity, and a revoked
	// gateway reports to no one.
	st.Adopt(identity)
	st.SaveTickets([]protocol.Ticket{syncTicket("KLTCSWDC")}, 1)
	if events, _ := st.Outbox(0, 10); len(events) != 0 {
		t.Fatalf("outbox after a new adoption: %+v", events)
	}
	st.Revoke(login)
	st.StartSession(session)
	if events, _ := st.Outbox(0, 10); len(events) != 0 {
		t.Fatalf("outbox of a revoked gateway: %+v", events)
	}
}

// Sessions from before the outbox get a UUID, for their end report.
func TestMigrateSessionUIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`PRAGMA user_version = 1; DROP TABLE outbox; DROP TABLE config;
		ALTER TABLE sessions DROP COLUMN uid; ALTER TABLE sessions DROP COLUMN seconds;
		INSERT INTO tickets (code, minutes, data_mb, down_kbps, up_kbps, created_at) VALUES ('A', 60, 0, 0, 0, 1);
		INSERT INTO sessions (ticket_code, mac, ip, started_at) VALUES ('A', 'm', 'i', 1), ('A', 'm', 'i', 1)`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sessions, err := st.ActiveSessions()
	if err != nil || len(sessions) != 2 || len(sessions[0].UID) != 36 || sessions[0].UID == sessions[1].UID {
		t.Fatalf("sessions after the migration: %+v, %v", sessions, err)
	}
}

func TestConfig(t *testing.T) {
	st := open(t)
	if _, err := st.Config(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Config before any = %v, want ErrNotFound", err)
	}
	if _, err := st.Adopt(identity); err != nil {
		t.Fatal(err)
	}
	c := protocol.ConfigPush{Rev: 13, SiteName: "WiFi Delmas 33", WalledGarden: []string{"wikipedia.org"}, BlockTethering: true,
		Plans: []protocol.Plan{{ID: "p1", Name: "3 è", TimeMode: protocol.TimeModeUsage, Minutes: 180, IdlePauseMinutes: 5}}}
	if err := st.SaveConfig(c); err != nil {
		t.Fatal(err)
	}
	got, err := st.Config()
	if err != nil || got.Rev != 13 || got.SiteName != c.SiteName || len(got.WalledGarden) != 1 || !got.BlockTethering ||
		len(got.Plans) != 1 || got.Plans[0] != c.Plans[0] {
		t.Fatalf("Config = %+v, %v, want %+v", got, err, c)
	}
	if id, _ := st.Identity(); id.ConfigRev != 13 {
		t.Fatalf("config_rev for hello = %d, want 13", id.ConfigRev)
	}
	// A new adoption forgets the previous controller's config.
	if _, err := st.Adopt(identity); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Config(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Config after a new adoption = %v, want ErrNotFound", err)
	}
	if id, _ := st.Identity(); id.ConfigRev != 0 {
		t.Fatalf("config_rev after a new adoption = %d, want 0", id.ConfigRev)
	}
}
