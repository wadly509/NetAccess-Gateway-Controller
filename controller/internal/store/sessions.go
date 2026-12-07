package store

import (
	"context"
	"errors"
	"log"
	"net"
	"net/netip"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"netaccess/protocol"
)

// sessionRetention is how long the sessions of a finished ticket stay after
// they end (decision K9): their MACs are personal data.
const sessionRetention = 90 * 24 * time.Hour

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Applied is what applying a session.report did.
type Applied struct {
	LastEventSeq int64 // last outbox event of the gateway stored
	// TicketsChanged is the site whose tickets got a new rev, for its
	// gateways, or "".
	TicketsChanged string
}

// totals are a session's counters.
type totals struct {
	seconds, up, down int64
}

// since returns how much each counter grew from prev; a counter never goes
// down.
func (t totals) since(prev totals) totals {
	return totals{max(0, t.seconds-prev.seconds), max(0, t.up-prev.up), max(0, t.down-prev.down)}
}

// ApplySessionReport applies a session.report of the gateway in one
// transaction, and records its seq. An event at or below the last seq stored
// is skipped: the gateway sends its outbox again after a reconnection
// (section 3.5).
func (s *Store) ApplySessionReport(ctx context.Context, gatewayID string, r protocol.SessionReport, now time.Time) (Applied, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Applied{}, err
	}
	defer tx.Rollback(ctx)
	var a Applied
	var siteID string
	var skewMS int64
	err = tx.QueryRow(ctx, `SELECT site_id::text, last_event_seq, coalesce(clock_skew_ms, 0) FROM gateways WHERE id = $1::uuid FOR UPDATE`,
		gatewayID).Scan(&siteID, &a.LastEventSeq, &skewMS)
	if errors.Is(err, pgx.ErrNoRows) {
		return Applied{}, ErrNotFound
	}
	if err != nil {
		return Applied{}, err
	}
	if r.Seq <= a.LastEventSeq {
		return a, nil
	}
	shared, err := applySession(ctx, tx, gatewayID, siteID, skewMS, r, now)
	if err != nil {
		return Applied{}, err
	}
	if shared {
		a.TicketsChanged = siteID
	}
	if _, err := tx.Exec(ctx, `UPDATE gateways SET last_event_seq = $2 WHERE id = $1::uuid`, gatewayID, r.Seq); err != nil {
		return Applied{}, err
	}
	a.LastEventSeq = r.Seq
	return a, tx.Commit(ctx)
}

// applySession stores a session's start or end, and counts what it used
// since its previous report. An event the controller cannot apply (a ticket
// of another site, a malformed field) is logged and skipped: refusing it
// would stop the gateway's outbox for good.
//
// The first report of a session may start its ticket's time: at the
// session's start by the controller's clock (activation), with skewMS, the
// gateway's last clock skew. The session keeps the gateway's own started_at.
func applySession(ctx context.Context, tx pgx.Tx, gatewayID, siteID string, skewMS int64, r protocol.SessionReport, now time.Time) (bool, error) {
	sess := r.Session
	skip := func(why string) (bool, error) {
		log.Printf("store: gateway %s: event %d skipped: %s", gatewayID, r.Seq, why)
		return false, nil
	}
	if _, err := net.ParseMAC(sess.MAC); err != nil || !uuidRE.MatchString(sess.ID) || sess.StartedAt.IsZero() {
		return skip("malformed session")
	}
	ip, err := netip.ParseAddr(sess.IP)
	if err != nil {
		return skip("malformed session")
	}
	var ticketID string
	var created time.Time
	err = tx.QueryRow(ctx, `SELECT id::text, created_at FROM tickets WHERE code = $1 AND site_id = $2::uuid`,
		sess.TicketCode, siteID).Scan(&ticketID, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return skip("ticket " + sess.TicketCode + " is not one of the site's")
	}
	if err != nil {
		return false, err
	}
	var prev totals
	var owner string
	var started *time.Time
	err = tx.QueryRow(ctx, `SELECT gateway_id::text, seconds, bytes_up, bytes_down FROM sessions WHERE id = $1::uuid FOR UPDATE`,
		sess.ID).Scan(&owner, &prev.seconds, &prev.up, &prev.down)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		at := activation(sess.StartedAt, skewMS, created, now)
		started = &at
	case err != nil:
		return false, err
	case owner != gatewayID:
		return skip("session " + sess.ID + " is another gateway's")
	}
	var endReason *string
	if sess.EndReason != "" {
		endReason = &sess.EndReason
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sessions (id, gateway_id, ticket_id, mac, ip, started_at, ended_at, end_reason,
			seconds, bytes_up, bytes_down)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4::macaddr, $5::inet, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (id) DO UPDATE SET ended_at = coalesce(excluded.ended_at, sessions.ended_at),
			end_reason = coalesce(excluded.end_reason, sessions.end_reason),
			seconds = greatest(sessions.seconds, excluded.seconds),
			bytes_up = greatest(sessions.bytes_up, excluded.bytes_up),
			bytes_down = greatest(sessions.bytes_down, excluded.bytes_down)`,
		sess.ID, gatewayID, ticketID, sess.MAC, ip.String(), sess.StartedAt, sess.EndedAt, endReason,
		sess.Seconds, sess.BytesUp, sess.BytesDown); err != nil {
		return false, err
	}
	used := totals{sess.Seconds, sess.BytesUp, sess.BytesDown}.since(prev)
	return countUse(ctx, tx, gatewayID, siteID, ticketID, started, used, now)
}

// activation returns when a session started by the controller's clock: the
// gateway's clock corrected by its skew (gateway minus controller), within
// [created, received]. A gateway whose clock is behind, such as a Raspberry
// Pi without RTC, would otherwise give its ticket an activated_at in the
// past, and every gateway of the site would see a continuous ticket expired
// (section 4.5).
func activation(started time.Time, skewMS int64, created, received time.Time) time.Time {
	at := started.Add(-time.Duration(skewMS) * time.Millisecond)
	if at.Before(created) {
		return created
	}
	if at.After(received) {
		return received
	}
	return at
}

// ApplyUsageReport adds what the gateway's active sessions used since their
// previous report. A report repeated, or about a session whose start has not
// arrived yet, changes nothing (section 3.3). It returns the site whose
// tickets got a new rev, or "".
func (s *Store) ApplyUsageReport(ctx context.Context, gatewayID string, r protocol.UsageReport, now time.Time) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// The site's row first: the report may touch several tickets, and one
	// shared between gateways has the site's row locked before its own
	// (countUse), like RevokeTicket does.
	var siteID, changed string
	err = tx.QueryRow(ctx, `SELECT s.id::text FROM gateways g JOIN sites s ON s.id = g.site_id
		WHERE g.id = $1::uuid FOR NO KEY UPDATE OF s`, gatewayID).Scan(&siteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	for _, u := range r.Sessions {
		if !uuidRE.MatchString(u.ID) {
			continue
		}
		var ticketID string
		var prev totals
		err := tx.QueryRow(ctx, `SELECT ticket_id::text, seconds, bytes_up, bytes_down FROM sessions
			WHERE id = $1::uuid AND gateway_id = $2::uuid FOR UPDATE`, u.ID, gatewayID).Scan(&ticketID, &prev.seconds, &prev.up, &prev.down)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		used := totals{u.Seconds, u.BytesUp, u.BytesDown}.since(prev)
		if used == (totals{}) {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE sessions SET seconds = seconds + $2, bytes_up = bytes_up + $3, bytes_down = bytes_down + $4
			WHERE id = $1::uuid`, u.ID, used.seconds, used.up, used.down); err != nil {
			return "", err
		}
		shared, err := countUse(ctx, tx, gatewayID, siteID, ticketID, nil, used, now)
		if err != nil {
			return "", err
		}
		if shared {
			changed = siteID
		}
	}
	return changed, tx.Commit(ctx)
}

// countUse adds what a session used to the gateway's traffic of the current
// hour, and to its ticket, whose first login may be started. The ticket's
// fields are running totals, so deleting old sessions does not change them.
//
// If the ticket has sessions on more than one gateway, it gets a new rev,
// and the site's gateways get its use on the others (section 4.4). The
// site's row is locked before the ticket's, as everywhere else. countUse
// reports whether the ticket got a new rev.
func countUse(ctx context.Context, tx pgx.Tx, gatewayID, siteID, ticketID string, started *time.Time, used totals, now time.Time) (bool, error) {
	if used.up+used.down > 0 {
		// Traffic counted offline falls in the hour the gateway reconnects:
		// reports give totals, not history (section 5).
		if _, err := tx.Exec(ctx, `INSERT INTO usage (gateway_id, hour, bytes_up, bytes_down) VALUES ($1::uuid, $2, $3, $4)
			ON CONFLICT (gateway_id, hour) DO UPDATE SET bytes_up = usage.bytes_up + excluded.bytes_up,
				bytes_down = usage.bytes_down + excluded.bytes_down`,
			gatewayID, now.UTC().Truncate(time.Hour), used.up, used.down); err != nil {
			return false, err
		}
	}
	var shared bool
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT gateway_id) > 1 FROM sessions WHERE ticket_id = $1::uuid`,
		ticketID).Scan(&shared); err != nil {
		return false, err
	}
	var rev *int64
	if shared {
		if err := tx.QueryRow(ctx, `UPDATE sites SET tickets_rev = tickets_rev + 1 WHERE id = $1::uuid RETURNING tickets_rev`,
			siteID).Scan(&rev); err != nil {
			return false, err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE tickets SET activated_at = least(activated_at, $2), bytes_used = bytes_used + $3,
		seconds_used = seconds_used + $4, rev = coalesce($5, rev) WHERE id = $1::uuid`,
		ticketID, started, used.up+used.down, used.seconds, rev)
	return shared, err
}

// DeleteOldSessions deletes the sessions ended more than 90 days ago whose
// ticket is finished. The sessions of a ticket still valid stay: they give
// the use of the ticket on each gateway (section 4.4). It returns how many
// sessions it deleted.
func (s *Store) DeleteOldSessions(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.Add(-sessionRetention)
	rows, err := s.pool.Query(ctx, `SELECT `+ticketColumns+` FROM tickets t
		WHERE EXISTS (SELECT 1 FROM sessions s WHERE s.ticket_id = t.id AND s.ended_at < $1)`, cutoff)
	if err != nil {
		return 0, err
	}
	tickets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Ticket, error) { return scanTicket(row) })
	if err != nil {
		return 0, err
	}
	var finished []string
	for _, t := range tickets {
		if t.state().Finished(now) {
			finished = append(finished, t.Code)
		}
	}
	if len(finished) == 0 {
		return 0, nil
	}
	res, err := s.pool.Exec(ctx, `DELETE FROM sessions s USING tickets t
		WHERE s.ticket_id = t.id AND s.ended_at < $1 AND t.code = ANY($2)`, cutoff, finished)
	return res.RowsAffected(), err
}

// Session is a session as the API shows it.
type Session struct {
	ID         string     `json:"id"`
	GatewayID  string     `json:"gateway_id"`
	MAC        string     `json:"mac"`
	IP         string     `json:"ip"`
	StartedAt  time.Time  `json:"started_at"` // gateway clock
	EndedAt    *time.Time `json:"ended_at"`
	EndReason  *string    `json:"end_reason"`
	Seconds    int64      `json:"seconds"`
	BytesUp    int64      `json:"bytes_up"`
	BytesDown  int64      `json:"bytes_down"`
	ReceivedAt time.Time  `json:"received_at"`
}

// TicketSessions returns the sessions of a ticket of the organization, the
// first first, or ErrNotFound if there is no such ticket.
func (s *Store) TicketSessions(ctx context.Context, organizationID, code string) ([]Session, error) {
	var ticketID string
	err := s.pool.QueryRow(ctx, `SELECT t.id::text FROM tickets t JOIN sites s ON s.id = t.site_id
		WHERE t.code = $1 AND s.organization_id = $2::uuid`, code, organizationID).Scan(&ticketID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text, gateway_id::text, mac::text, host(ip), started_at, ended_at, end_reason,
			seconds, bytes_up, bytes_down, received_at
		FROM sessions WHERE ticket_id = $1::uuid ORDER BY started_at, id`, ticketID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Session, error) {
		var s Session
		err := row.Scan(&s.ID, &s.GatewayID, &s.MAC, &s.IP, &s.StartedAt, &s.EndedAt, &s.EndReason,
			&s.Seconds, &s.BytesUp, &s.BytesDown, &s.ReceivedAt)
		return s, err
	})
}
