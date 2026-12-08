// Package store keeps tickets and sessions in a local SQLite database, so the
// gateway keeps selling and enforcing access when the controller is unreachable.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"netaccess/protocol"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrAdopted refuses local tickets: the controller the gateway adopted is
	// the only source of tickets (docs/controller-konsepsyon.md, section 2.5).
	ErrAdopted = errors.New("this gateway was adopted by a controller, which now creates its tickets")
)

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

// migrations change the schema above, in order. PRAGMA user_version counts
// the ones applied.
var migrations = []string{
	// 1: the ticket fields of a controller (docs/controller-konsepsyon.md, section 4.9).
	`ALTER TABLE tickets ADD COLUMN time_mode TEXT NOT NULL DEFAULT 'continuous';
	ALTER TABLE tickets ADD COLUMN idle_pause_minutes INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN idle_threshold_kb_per_min INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN valid_until INTEGER; -- NULL: no limit, for the gateway's own tickets
	ALTER TABLE tickets ADD COLUMN seconds_used INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN revoked INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN bytes_elsewhere INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN seconds_elsewhere INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN replaced_at INTEGER;
	ALTER TABLE tickets ADD COLUMN finished_at INTEGER; -- first seen finished`,
	// 2: session reports (sections 3.5 and 4.6). Without AUTOINCREMENT, an
	// empty outbox could give a seq again, which the controller would skip.
	`CREATE TABLE outbox (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT,
		type       TEXT NOT NULL,
		data       TEXT NOT NULL, -- JSON
		created_at INTEGER NOT NULL
	);
	ALTER TABLE sessions ADD COLUMN uid TEXT; -- random UUID, the session's ID for the controller
	ALTER TABLE sessions ADD COLUMN seconds INTEGER NOT NULL DEFAULT 0; -- connected time
	UPDATE sessions SET uid = lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' ||
		substr(hex(randomblob(2)), 2) || '-' || substr('89ab', 1 + abs(random()) % 4, 1) ||
		substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6)));`,
	// 3: the last config.push applied (section 4.9).
	`CREATE TABLE config (
		id   INTEGER PRIMARY KEY CHECK (id = 1),
		rev  INTEGER NOT NULL,
		data TEXT NOT NULL -- JSON
	);`,
}

// Ticket is a prepaid access code. Its time starts at the first login.
type Ticket struct {
	Code     string
	TimeMode string
	Minutes  int
	// Usage mode: the session pauses after IdlePauseMinutes minutes in a row
	// with less than IdleThresholdKBPerMin KB (0 never pauses; section 4.6).
	IdlePauseMinutes      int
	IdleThresholdKBPerMin int
	DataMB                int       // 0 means unlimited
	DownKbps              int       // 0 means unlimited
	UpKbps                int       // 0 means unlimited
	ValidUntil            time.Time // zero means no limit
	CreatedAt             time.Time
	ActivatedAt           time.Time // zero until the first login, here or on another gateway of the site
	BytesUsed             int64     // on this gateway
	SecondsUsed           int64     // on this gateway
	Revoked               bool
	// Used on the other gateways of the site, from the controller.
	BytesElsewhere   int64
	SecondsElsewhere int64
}

// ExpiresAt returns when the ticket's time runs out, or the zero time if it was never used.
func (t Ticket) ExpiresAt() time.Time {
	if t.ActivatedAt.IsZero() {
		return time.Time{}
	}
	return t.ActivatedAt.Add(time.Duration(t.Minutes) * time.Minute)
}

// State returns what decides whether the ticket can still be used, counting
// its use on the other gateways of the site.
func (t Ticket) State() protocol.TicketState {
	return protocol.TicketState{
		TimeMode: t.TimeMode, Minutes: t.Minutes, DataMB: t.DataMB, ValidUntil: t.ValidUntil,
		Revoked: t.Revoked, ActivatedAt: t.ActivatedAt,
		BytesUsed: t.BytesUsed + t.BytesElsewhere, SecondsUsed: t.SecondsUsed + t.SecondsElsewhere,
	}
}

// Session is one device's use of a ticket.
type Session struct {
	ID         int64
	UID        string // random UUID, the session's ID for the controller
	TicketCode string
	MAC        string
	IP         string
	StartedAt  time.Time
	Seconds    int64 // connected time
	BytesUp    int64
	BytesDown  int64
}

type Store struct {
	db *sql.DB
}

// Open opens (and creates if needed) the database at path, and brings its
// schema up to date.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// migrate creates the schema and applies the migrations not applied yet, in
// one transaction. BEGIN IMMEDIATE takes the write lock at once, so the
// gateway and a command started next to it cannot both apply one.
func migrate(db *sql.DB) (err error) {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	var version int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		if _, err := conn.ExecContext(ctx, migrations[i]); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(migrations))); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func (s *Store) Close() error { return s.db.Close() }

// CreateTickets generates n tickets with the given limits. A gateway that
// adopted a controller refuses with ErrAdopted.
func (s *Store) CreateTickets(n, minutes, dataMB, downKbps, upKbps int) ([]Ticket, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var adopted bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM controller)`).Scan(&adopted); err != nil {
		return nil, err
	}
	if adopted {
		return nil, ErrAdopted
	}
	now := time.Now()
	var tickets []Ticket
	for range n {
		t := Ticket{Code: protocol.NewCode(8), TimeMode: protocol.TimeModeContinuous, Minutes: minutes,
			DataMB: dataMB, DownKbps: downKbps, UpKbps: upKbps, CreatedAt: now}
		_, err := tx.Exec(`INSERT INTO tickets (code, minutes, data_mb, down_kbps, up_kbps, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			t.Code, t.Minutes, t.DataMB, t.DownKbps, t.UpKbps, now.Unix())
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, t)
	}
	return tickets, tx.Commit()
}

const ticketColumns = `code, time_mode, minutes, idle_pause_minutes, idle_threshold_kb_per_min, data_mb, down_kbps, up_kbps,
	valid_until, created_at, activated_at, bytes_used, seconds_used, revoked, bytes_elsewhere, seconds_elsewhere`

func scanTicket(row interface{ Scan(...any) error }) (Ticket, error) {
	var t Ticket
	var created int64
	var validUntil, activated sql.NullInt64
	err := row.Scan(&t.Code, &t.TimeMode, &t.Minutes, &t.IdlePauseMinutes, &t.IdleThresholdKBPerMin, &t.DataMB, &t.DownKbps,
		&t.UpKbps, &validUntil, &created, &activated, &t.BytesUsed, &t.SecondsUsed, &t.Revoked, &t.BytesElsewhere, &t.SecondsElsewhere)
	t.CreatedAt = time.Unix(created, 0)
	if validUntil.Valid {
		t.ValidUntil = time.Unix(validUntil.Int64, 0)
	}
	if activated.Valid {
		t.ActivatedAt = time.Unix(activated.Int64, 0)
	}
	return t, err
}

// unixOrNull stores an optional time as Unix seconds, or NULL.
func unixOrNull(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

// SaveTickets stores tickets from the controller, and the rev they bring the
// gateway to, in one transaction. A ticket the gateway already has keeps the
// data and time counted here, and its first login is the earliest one known.
func (s *Store) SaveTickets(tickets []protocol.Ticket, rev int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO tickets (code, time_mode, minutes, idle_pause_minutes, idle_threshold_kb_per_min,
			data_mb, down_kbps, up_kbps, valid_until, revoked, activated_at, bytes_elsewhere, seconds_elsewhere, replaced_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (code) DO UPDATE SET revoked = excluded.revoked,
			activated_at = min(coalesce(activated_at, excluded.activated_at), coalesce(excluded.activated_at, activated_at)),
			bytes_elsewhere = excluded.bytes_elsewhere, seconds_elsewhere = excluded.seconds_elsewhere,
			replaced_at = excluded.replaced_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := time.Now().Unix()
	for _, t := range tickets {
		if _, err := stmt.Exec(t.Code, t.TimeMode, t.Minutes, t.IdlePauseMinutes, t.IdleThresholdKBPerMin,
			t.DataMB, t.DownKbps, t.UpKbps, t.ValidUntil.Unix(), t.Revoked, unixOrNull(t.ActivatedAt),
			t.BytesElsewhere, t.SecondsElsewhere, unixOrNull(t.ReplacedAt), now); err != nil {
			return fmt.Errorf("ticket %s: %w", t.Code, err)
		}
	}
	if _, err := tx.Exec(`UPDATE controller SET tickets_rev = ?`, rev); err != nil {
		return err
	}
	return tx.Commit()
}

// Clean notes when it first sees each ticket finished, and deletes the
// tickets finished for longer than keep whose valid_until passed, with their
// sessions (section 4.8). Before valid_until, the controller may send a
// ticket again, for example with a new rev from another gateway's report: it
// would come back with the data and time counted here at zero, and could
// open sessions again. The reports of the deleted sessions are in the
// outbox, or with the controller already. It returns how many tickets it
// deleted.
func (s *Store) Clean(now time.Time, keep time.Duration) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT ` + ticketColumns + ` FROM tickets WHERE finished_at IS NULL`)
	if err != nil {
		return 0, err
	}
	var finished []string
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if t.State().Finished(now) {
			finished = append(finished, t.Code)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	for _, code := range finished {
		if _, err := tx.Exec(`UPDATE tickets SET finished_at = ? WHERE code = ?`, now.Unix(), code); err != nil {
			return 0, err
		}
	}
	// A session still active keeps its ticket until it ends. The gateway's
	// own tickets have no valid_until: no controller sends them again.
	const old = `SELECT code FROM tickets WHERE finished_at < ? AND (valid_until IS NULL OR valid_until < ?)
		AND code NOT IN (SELECT ticket_code FROM sessions WHERE ended_at IS NULL)`
	cutoff := now.Add(-keep).Unix()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE ticket_code IN (`+old+`)`, cutoff, now.Unix()); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM tickets WHERE code IN (`+old+`)`, cutoff, now.Unix())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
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
	rows, err := s.db.Query(`SELECT id, uid, ticket_code, mac, ip, started_at, seconds, bytes_up, bytes_down
		FROM sessions WHERE ended_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		var sess Session
		var started int64
		if err := rows.Scan(&sess.ID, &sess.UID, &sess.TicketCode, &sess.MAC, &sess.IP, &started, &sess.Seconds,
			&sess.BytesUp, &sess.BytesDown); err != nil {
			return nil, err
		}
		sess.StartedAt = time.Unix(started, 0)
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}

// StartSession records a new session and starts the ticket's clock if this
// is its first use. Its report goes into the outbox in the same transaction.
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
	uid := newUUID()
	res, err := tx.Exec(`INSERT INTO sessions (uid, ticket_code, mac, ip, started_at) VALUES (?, ?, ?, ?, ?)`,
		uid, sess.TicketCode, sess.MAC, sess.IP, sess.StartedAt.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	report := protocol.Session{ID: uid, TicketCode: sess.TicketCode, MAC: sess.MAC, IP: sess.IP, StartedAt: time.Unix(sess.StartedAt.Unix(), 0)}
	if err := addReport(tx, protocol.EventStart, report, sess.StartedAt); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// EndSession marks a session as ended, after seconds more of connected time,
// which its ticket counts too. Its report goes into the outbox in the same
// transaction.
func (s *Store) EndSession(id int64, at time.Time, reason string, seconds int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var r protocol.Session
	var started int64
	err = tx.QueryRow(`UPDATE sessions SET ended_at = ?, end_reason = ?, seconds = seconds + ? WHERE id = ?
		RETURNING uid, ticket_code, mac, ip, started_at, seconds, bytes_up, bytes_down`, at.Unix(), reason, seconds, id).
		Scan(&r.ID, &r.TicketCode, &r.MAC, &r.IP, &started, &r.Seconds, &r.BytesUp, &r.BytesDown)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tickets SET seconds_used = seconds_used + ? WHERE code = ?`, seconds, r.TicketCode); err != nil {
		return err
	}
	ended := time.Unix(at.Unix(), 0)
	r.StartedAt, r.EndedAt, r.EndReason = time.Unix(started, 0), &ended, reason
	if err := addReport(tx, protocol.EventEnd, r, at); err != nil {
		return err
	}
	return tx.Commit()
}

// addReport adds a session.report to the outbox. A gateway on its own, or
// revoked, reports to no controller.
func addReport(tx *sql.Tx, event string, sess protocol.Session, now time.Time) error {
	var reports bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM controller WHERE revoked_at IS NULL)`).Scan(&reports); err != nil || !reports {
		return err
	}
	data, err := json.Marshal(protocol.SessionReport{Event: event, Session: sess})
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO outbox (type, data, created_at) VALUES (?, ?, ?)`, protocol.TypeSessionReport, data, now.Unix())
	return err
}

// Outbox returns up to limit session reports after seq, in order.
func (s *Store) Outbox(after int64, limit int) ([]protocol.SessionReport, error) {
	rows, err := s.db.Query(`SELECT seq, data FROM outbox WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []protocol.SessionReport
	for rows.Next() {
		var seq int64
		var data []byte
		if err := rows.Scan(&seq, &data); err != nil {
			return nil, err
		}
		var r protocol.SessionReport
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("outbox event %d: %w", seq, err)
		}
		r.Seq = seq
		reports = append(reports, r)
	}
	return reports, rows.Err()
}

// AckOutbox deletes the events up to upto, which the controller stored.
func (s *Store) AckOutbox(upto int64) error {
	_, err := s.db.Exec(`DELETE FROM outbox WHERE seq <= ?`, upto)
	return err
}

// ResumeOutbox deletes the events up to lastEventSeq, the last one the
// controller stored, and makes the next event's seq greater than it: after
// the gateway's database came back from an old backup, the controller would
// skip new events with seqs it already has (section 3.5).
func (s *Store) ResumeOutbox(lastEventSeq int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM outbox WHERE seq <= ?1`,
		`INSERT INTO sqlite_sequence (name, seq) SELECT 'outbox', 0 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'outbox')`,
		`UPDATE sqlite_sequence SET seq = max(seq, ?1) WHERE name = 'outbox'`,
	} {
		if _, err := tx.Exec(q, lastEventSeq); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// AddUsage adds traffic and connected time to a session and to its ticket.
func (s *Store) AddUsage(sess Session, up, down, seconds int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE sessions SET bytes_up = bytes_up + ?, bytes_down = bytes_down + ?, seconds = seconds + ? WHERE id = ?`,
		up, down, seconds, sess.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tickets SET bytes_used = bytes_used + ?, seconds_used = seconds_used + ? WHERE code = ?`,
		up+down, seconds, sess.TicketCode); err != nil {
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

// Adopt replaces the gateway's identity with a new adoption, and deletes
// every ticket, with its sessions: the controller becomes the only source of
// tickets, and sends those of its site (section 2.5). It returns how many
// tickets it deleted.
func (s *Store) Adopt(id Identity) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM tickets`).Scan(&n); err != nil {
		return 0, err
	}
	// The outbox holds reports of the previous identity's sessions, and the
	// config came from its controller.
	for _, q := range []string{`DELETE FROM sessions`, `DELETE FROM tickets`, `DELETE FROM outbox`, `DELETE FROM config`} {
		if _, err := tx.Exec(q); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO controller (id, gateway_id, controller_url, token, pin) VALUES (1, ?, ?, ?, ?)`,
		id.GatewayID, id.ControllerURL, id.Token, id.Pin); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// Revoke forgets the gateway's token, and the tickets no one used yet: the
// controller revoked the gateway (section 2.3). Sessions in progress run on.
func (s *Store) Revoke(at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE controller SET token = NULL, revoked_at = ?`, at.Unix()); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM tickets WHERE activated_at IS NULL`); err != nil {
		return err
	}
	return tx.Commit()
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

// SaveConfig keeps a config the gateway applied, and its rev for hello.
func (s *Store) SaveConfig(c protocol.ConfigPush) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO config (id, rev, data) VALUES (1, ?, ?)`, c.Rev, data); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE controller SET config_rev = ?`, c.Rev); err != nil {
		return err
	}
	return tx.Commit()
}

// Config returns the last config the gateway applied, or ErrNotFound if its
// controller never sent one.
func (s *Store) Config() (protocol.ConfigPush, error) {
	var data []byte
	err := s.db.QueryRow(`SELECT data FROM config`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ConfigPush{}, ErrNotFound
	}
	if err != nil {
		return protocol.ConfigPush{}, err
	}
	var c protocol.ConfigPush
	return c, json.Unmarshal(data, &c)
}
