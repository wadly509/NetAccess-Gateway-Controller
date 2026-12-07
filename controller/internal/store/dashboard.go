package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// SiteInfo is a site as the dashboard lists it.
type SiteInfo struct {
	ID       string
	Name     string
	Timezone string   // IANA name; the dashboard shows the site's times in it
	Active   []string // IDs of its active gateways
	Pending  int      // gateways not adopted yet
}

const siteInfoQuery = `SELECT s.id::text, s.name, s.timezone,
		coalesce(array_agg(g.id::text ORDER BY g.id) FILTER (WHERE g.status = 'active'), '{}'),
		count(g.id) FILTER (WHERE g.status = 'pending')
	FROM sites s LEFT JOIN gateways g ON g.site_id = s.id
	WHERE s.organization_id = $1::uuid`

func scanSiteInfo(row pgx.Row) (SiteInfo, error) {
	var s SiteInfo
	err := row.Scan(&s.ID, &s.Name, &s.Timezone, &s.Active, &s.Pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return SiteInfo{}, ErrNotFound
	}
	return s, err
}

// Sites returns the sites of the organization, by name.
func (s *Store) Sites(ctx context.Context, organizationID string) ([]SiteInfo, error) {
	rows, err := s.pool.Query(ctx, siteInfoQuery+` GROUP BY s.id ORDER BY s.name, s.id`, organizationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SiteInfo, error) { return scanSiteInfo(row) })
}

// Site returns a site of the organization, or ErrNotFound.
func (s *Store) Site(ctx context.Context, organizationID, id string) (SiteInfo, error) {
	return scanSiteInfo(s.pool.QueryRow(ctx, siteInfoQuery+` AND s.id = $2::uuid GROUP BY s.id`, organizationID, id))
}

// SiteGateways returns the gateways of a site of the organization, oldest
// first, the revoked ones last.
func (s *Store) SiteGateways(ctx context.Context, organizationID, siteID string) ([]Gateway, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+gatewayColumns+` FROM gateways g JOIN sites s ON s.id = g.site_id
		WHERE g.site_id = $1::uuid AND s.organization_id = $2::uuid
		ORDER BY g.status = 'revoked', g.created_at, g.id`, siteID, organizationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Gateway, error) { return scanGateway(row) })
}

// BatchInfo is a ticket batch as the dashboard lists it.
type BatchInfo struct {
	ID         string
	PlanName   string
	Count      int
	PriceHTG   int // of its tickets, which copied the plan's
	ValidUntil time.Time
	CreatedBy  string // email
	CreatedAt  time.Time
	PrintedAt  *time.Time
}

// SiteBatches returns the latest limit ticket batches of a site of the
// organization, newest first.
func (s *Store) SiteBatches(ctx context.Context, organizationID, siteID string, limit int) ([]BatchInfo, error) {
	// Every batch has tickets, all with the same price and valid_until.
	rows, err := s.pool.Query(ctx, `SELECT b.id::text, p.name, b.count, t.price_htg, t.valid_until, u.email, b.created_at, b.printed_at
		FROM ticket_batches b
		JOIN sites s ON s.id = b.site_id
		JOIN plans p ON p.id = b.plan_id
		JOIN users u ON u.id = b.created_by
		JOIN LATERAL (SELECT price_htg, valid_until FROM tickets WHERE batch_id = b.id LIMIT 1) t ON true
		WHERE b.site_id = $1::uuid AND s.organization_id = $2::uuid
		ORDER BY b.created_at DESC, b.id LIMIT $3`, siteID, organizationID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BatchInfo, error) {
		var b BatchInfo
		err := row.Scan(&b.ID, &b.PlanName, &b.Count, &b.PriceHTG, &b.ValidUntil, &b.CreatedBy, &b.CreatedAt, &b.PrintedAt)
		return b, err
	})
}

// PrintBatch is a ticket batch as its print page shows it.
type PrintBatch struct {
	ID        string
	SiteID    string
	SiteName  string
	Timezone  string
	PlanName  string
	Count     int
	CreatedAt time.Time
	PrintedAt time.Time // first time the print page was opened
	Tickets   []PrintTicket
}

// PrintTicket is a ticket of a printed batch.
type PrintTicket struct {
	Code       string
	PriceHTG   int
	ValidUntil time.Time
	Revoked    bool
}

// PrintBatchOf returns a ticket batch of the user's organization, with its
// tickets by code, for its print page, or ErrNotFound. The first print sets
// the batch's printed_at, and every print is recorded in the audit log
// (section 5).
func (s *Store) PrintBatchOf(ctx context.Context, user User, id string, now time.Time) (PrintBatch, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PrintBatch{}, err
	}
	defer tx.Rollback(ctx)
	b := PrintBatch{ID: id}
	var printedAt *time.Time
	// The lock makes a single one of two prints at once the first.
	err = tx.QueryRow(ctx, `SELECT b.site_id::text, s.name, s.timezone, p.name, b.count, b.created_at, b.printed_at
		FROM ticket_batches b JOIN sites s ON s.id = b.site_id JOIN plans p ON p.id = b.plan_id
		WHERE b.id = $1::uuid AND s.organization_id = $2::uuid FOR UPDATE OF b`, id, user.OrganizationID).Scan(
		&b.SiteID, &b.SiteName, &b.Timezone, &b.PlanName, &b.Count, &b.CreatedAt, &printedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PrintBatch{}, ErrNotFound
	}
	if err != nil {
		return PrintBatch{}, err
	}
	first := printedAt == nil
	if first {
		if _, err := tx.Exec(ctx, `UPDATE ticket_batches SET printed_at = $2 WHERE id = $1::uuid`, id, now); err != nil {
			return PrintBatch{}, err
		}
		printedAt = &now
	}
	b.PrintedAt = *printedAt
	rows, err := tx.Query(ctx, `SELECT code, price_htg, valid_until, revoked_at IS NOT NULL FROM tickets
		WHERE batch_id = $1::uuid ORDER BY code`, id)
	if err != nil {
		return PrintBatch{}, err
	}
	b.Tickets, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PrintTicket, error) {
		var t PrintTicket
		err := row.Scan(&t.Code, &t.PriceHTG, &t.ValidUntil, &t.Revoked)
		return t, err
	})
	if err != nil {
		return PrintBatch{}, err
	}
	if err := audit(ctx, tx, user, "ticket_batch.print", "ticket_batch:"+id, map[string]any{"first": first}); err != nil {
		return PrintBatch{}, err
	}
	return b, tx.Commit(ctx)
}

// EndUserSession ends the dashboard session whose cookie has the hash
// tokenHash: a logout.
func (s *Store) EndUserSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM user_sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// DeleteExpiredUserSessions deletes the dashboard sessions expired at now,
// and returns how many it deleted.
func (s *Store) DeleteExpiredUserSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.pool.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at <= $1`, now)
	return res.RowsAffected(), err
}
