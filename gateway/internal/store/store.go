// Package store keeps tickets and sessions in a local SQLite database, so the
// gateway keeps selling and enforcing access when the controller is unreachable.
package store

import (
	"database/sql"
	"errors"
	"time"

	_ "modernc.org/sqlite"

	"netaccess/protocol"
)

var ErrNotFound = errors.New("not found")

const schema = `
CREATE TABLE IF NOT EXISTS tickets (
	code         TEXT PRIMARY KEY,
	minutes      INTEGER NOT NULL,
	data_mb      INTEGER NOT NULL,
	down_kbps    INTEGER NOT NULL,
	up_kbps      INTEGER NOT NULL,
	created_at   INTEGER NOT NULL,
	activated_at INTEGER,
	bytes_used   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS sessions (
	id          INTEGER PRIMARY KEY,
	ticket_code TEXT NOT NULL REFERENCES tickets(code),
	mac         TEXT NOT NULL,
	ip          TEXT NOT NULL,
	started_at  INTEGER NOT NULL,
	ended_at    INTEGER,
	end_reason  TEXT,
	bytes_up    INTEGER NOT NULL DEFAULT 0,
	bytes_down  INTEGER NOT NULL DEFAULT 0
);
-- The gateway's identity with the controller it adopted. It lives in this
-- database, so a gateway whose database is erased must adopt again.
CREATE TABLE IF NOT EXISTS controller (
	id             INTEGER PRIMARY KEY CHECK (id = 1),
	gateway_id     TEXT NOT NULL,
	controller_url TEXT NOT NULL, -- WebSocket URL given at adoption
	token          TEXT,          -- NULL once revoked
	pin            TEXT NOT NULL, -- pin of the controller's own certificate; empty for a public one
	config_rev     INTEGER NOT NULL DEFAULT 0,
	tickets_rev    INTEGER NOT NULL DEFAULT 0,
	revoked_at     INTEGER
);
`

// Ticket is a prepaid access code. Its time starts at the first login.
type Ticket struct {
	Code        string
	Minutes     int
	DataMB      int // 0 means unlimited
	DownKbps    int // 0 means unlimited
	UpKbps      int // 0 means unlimited
	CreatedAt   time.Time
	ActivatedAt time.Time // zero until the first login
	BytesUsed   int64
}

// ExpiresAt returns when the ticket's time runs out, or the zero time if it was never used.
func (t Ticket) ExpiresAt() time.Time {
	if t.ActivatedAt.IsZero() {
		return time.Time{}
	}
	return t.ActivatedAt.Add(time.Duration(t.Minutes) * time.Minute)
}

// Expired reports whether the ticket's time has run out.
func (t Ticket) Expired(now time.Time) bool {
	return !t.ActivatedAt.IsZero() && !now.Before(t.ExpiresAt())
}

// QuotaExceeded reports whether the ticket has used all its data.
func (t Ticket) QuotaExceeded() bool {
	return t.DataMB > 0 && t.BytesUsed >= int64(t.DataMB)<<20
}

// Session is one device's use of a ticket.
type Session struct {
	ID         int64
	TicketCode string
	MAC        string
	IP         string
	StartedAt  time.Time
	BytesUp    int64
	BytesDown  int64
}

type Store struct {
	db *sql.DB
}

// Open opens (and creates if needed) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// CreateTickets generates n tickets with the given limits.
func (s *Store) CreateTickets(n, minutes, dataMB, downKbps, upKbps int) ([]Ticket, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now()
	var tickets []Ticket
	for range n {
		t := Ticket{Code: protocol.NewCode(8), Minutes: minutes, DataMB: dataMB, DownKbps: downKbps, UpKbps: upKbps, CreatedAt: now}
		_, err := tx.Exec(`INSERT INTO tickets (code, minutes, data_mb, down_kbps, up_kbps, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			t.Code, t.Minutes, t.DataMB, t.DownKbps, t.UpKbps, now.Unix())
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, t)
	}
	return tickets, tx.Commit()
}

const ticketColumns = `code, minutes, data_mb, down_kbps, up_kbps, created_at, activated_at, bytes_used`

func scanTicket(row interface{ Scan(...any) error }) (Ticket, error) {
	var t Ticket
	var created int64
	var activated sql.NullInt64
	err := row.Scan(&t.Code, &t.Minutes, &t.DataMB, &t.DownKbps, &t.UpKbps, &created, &activated, &t.BytesUsed)
	t.CreatedAt = time.Unix(created, 0)
	if activated.Valid {
		t.ActivatedAt = time.Unix(activated.Int64, 0)
	}
	return t, err
}

// Ticket returns the ticket with the given code, or ErrNotFound.
func (s *Store) Ticket(code string) (Ticket, error) {
	t, err := scanTicket(s.db.QueryRow(`SELECT `+ticketColumns+` FROM tickets WHERE code = ?`, code))
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, ErrNotFound
	}
	return t, err
}

// Tickets returns all tickets, oldest first.
func (s *Store) Tickets() ([]Ticket, error) {
	rows, err := s.db.Query(`SELECT ` + ticketColumns + ` FROM tickets ORDER BY created_at, code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tickets []Ticket
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, t)
	}
	return tickets, rows.Err()
}

// ActiveSessions returns the sessions that have not ended.
func (s *Store) ActiveSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT id, ticket_code, mac, ip, started_at, bytes_up, bytes_down FROM sessions WHERE ended_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		var sess Session
		var started int64
		if err := rows.Scan(&sess.ID, &sess.TicketCode, &sess.MAC, &sess.IP, &started, &sess.BytesUp, &sess.BytesDown); err != nil {
			return nil, err
		}
		sess.StartedAt = time.Unix(started, 0)
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}

// StartSession records a new session and starts the ticket's clock if this is its first use.
func (s *Store) StartSession(sess Session) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE tickets SET activated_at = ? WHERE code = ? AND activated_at IS NULL`,
		sess.StartedAt.Unix(), sess.TicketCode); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO sessions (ticket_code, mac, ip, started_at) VALUES (?, ?, ?, ?)`,
		sess.TicketCode, sess.MAC, sess.IP, sess.StartedAt.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// EndSession marks a session as ended.
func (s *Store) EndSession(id int64, at time.Time, reason string) error {
	_, err := s.db.Exec(`UPDATE sessions SET ended_at = ?, end_reason = ? WHERE id = ?`, at.Unix(), reason, id)
	return err
}

// AddUsage adds traffic to a session and to its ticket.
func (s *Store) AddUsage(sess Session, up, down int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE sessions SET bytes_up = bytes_up + ?, bytes_down = bytes_down + ? WHERE id = ?`, up, down, sess.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tickets SET bytes_used = bytes_used + ? WHERE code = ?`, up+down, sess.TicketCode); err != nil {
		return err
	}
	return tx.Commit()
}

// Identity is what the gateway keeps of its adoption.
type Identity struct {
	GatewayID     string
	ControllerURL string
	Token         string // empty once revoked
	Pin           string // empty when the controller has a public certificate
	ConfigRev     int64
	TicketsRev    int64
	RevokedAt     time.Time // zero unless revoked
}

// Identity returns the gateway's identity, or ErrNotFound if it never
// adopted a controller.
func (s *Store) Identity() (Identity, error) {
	var id Identity
	var token sql.NullString
	var revoked sql.NullInt64
	err := s.db.QueryRow(`SELECT gateway_id, controller_url, token, pin, config_rev, tickets_rev, revoked_at FROM controller`).
		Scan(&id.GatewayID, &id.ControllerURL, &token, &id.Pin, &id.ConfigRev, &id.TicketsRev, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	id.Token = token.String
	if revoked.Valid {
		id.RevokedAt = time.Unix(revoked.Int64, 0)
	}
	return id, err
}

// SaveIdentity replaces the gateway's identity with a new adoption.
func (s *Store) SaveIdentity(id Identity) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO controller (id, gateway_id, controller_url, token, pin) VALUES (1, ?, ?, ?, ?)`,
		id.GatewayID, id.ControllerURL, id.Token, id.Pin)
	return err
}

// Revoke forgets the gateway's token: the controller revoked it.
func (s *Store) Revoke(at time.Time) error {
	_, err := s.db.Exec(`UPDATE controller SET token = NULL, revoked_at = ?`, at.Unix())
	return err
}

// Revoked reports whether the controller revoked the gateway.
func (s *Store) Revoked() (bool, error) {
	var revoked bool
	err := s.db.QueryRow(`SELECT revoked_at IS NOT NULL FROM controller`).Scan(&revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return revoked, err
}
