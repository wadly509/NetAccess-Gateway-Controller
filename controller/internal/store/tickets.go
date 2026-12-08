package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"netaccess/protocol"
)

var (
	ErrNoPlan        = errors.New("no such plan")
	ErrTicketRevoked = errors.New("ticket already revoked")
)

// Plan is a kind of ticket on sale. Tickets copy its limits and price when
// they are created.
type Plan struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	TimeMode              string    `json:"time_mode"`
	Minutes               int       `json:"minutes"`
	IdlePauseMinutes      int       `json:"idle_pause_minutes"`        // usage mode only, 0 means never
	IdleThresholdKBPerMin int       `json:"idle_threshold_kb_per_min"` // a minute with less traffic counts as idle
	DataMB                int       `json:"data_mb"`                   // 0 means unlimited
	DownKbps              int       `json:"down_kbps"`                 // 0 means unlimited
	UpKbps                int       `json:"up_kbps"`                   // 0 means unlimited
	PriceHTG              int       `json:"price_htg"`
	CreatedAt             time.Time `json:"created_at"`
}

const planColumns = `id::text, name, time_mode, minutes, idle_pause_minutes, idle_threshold_kb_per_min,
	data_mb, down_kbps, up_kbps, price_htg, created_at`

func scanPlan(row pgx.Row) (Plan, error) {
	var p Plan
	err := row.Scan(&p.ID, &p.Name, &p.TimeMode, &p.Minutes, &p.IdlePauseMinutes, &p.IdleThresholdKBPerMin,
		&p.DataMB, &p.DownKbps, &p.UpKbps, &p.PriceHTG, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, ErrNoPlan
	}
	return p, err
}

// CreatePlan creates a plan in the user's organization. The config_rev of
// every site goes up, as with UpdatePlan.
func (s *Store) CreatePlan(ctx context.Context, user User, p Plan) (Plan, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Plan{}, err
	}
	defer tx.Rollback(ctx)
	p, err = scanPlan(tx.QueryRow(ctx, `INSERT INTO plans (organization_id, name, time_mode, minutes, idle_pause_minutes,
			idle_threshold_kb_per_min, data_mb, down_kbps, up_kbps, price_htg)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+planColumns,
		user.OrganizationID, p.Name, p.TimeMode, p.Minutes, p.IdlePauseMinutes, p.IdleThresholdKBPerMin,
		p.DataMB, p.DownKbps, p.UpKbps, p.PriceHTG))
	if err != nil {
		return Plan{}, err
	}
	// config.push carries the plans.
	if _, err := tx.Exec(ctx, `UPDATE sites SET config_rev = config_rev + 1 WHERE organization_id = $1::uuid`, user.OrganizationID); err != nil {
		return Plan{}, err
	}
	if err := audit(ctx, tx, user, "plan.create", "plan:"+p.ID, p); err != nil {
		return Plan{}, err
	}
	return p, tx.Commit(ctx)
}

// Plans returns the plans of the organization on sale, oldest first.
func (s *Store) Plans(ctx context.Context, organizationID string) ([]Plan, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+planColumns+` FROM plans
		WHERE organization_id = $1::uuid AND archived_at IS NULL ORDER BY created_at, id`, organizationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Plan, error) { return scanPlan(row) })
}

// UpdatePlan changes a plan of the user's organization with change, whose
// error it returns. Tickets keep the limits and price they were created
// with. The config_rev of every site goes up, since config.push carries the
// plans (section 5).
func (s *Store) UpdatePlan(ctx context.Context, user User, id string, change func(*Plan) error) (Plan, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Plan{}, err
	}
	defer tx.Rollback(ctx)
	p, err := scanPlan(tx.QueryRow(ctx, `SELECT `+planColumns+` FROM plans
		WHERE id = $1::uuid AND organization_id = $2::uuid AND archived_at IS NULL FOR UPDATE`, id, user.OrganizationID))
	if err != nil {
		return Plan{}, err
	}
	if err := change(&p); err != nil {
		return Plan{}, err
	}
	p, err = scanPlan(tx.QueryRow(ctx, `UPDATE plans SET name = $2, time_mode = $3, minutes = $4, idle_pause_minutes = $5,
			idle_threshold_kb_per_min = $6, data_mb = $7, down_kbps = $8, up_kbps = $9, price_htg = $10
		WHERE id = $1::uuid RETURNING `+planColumns,
		id, p.Name, p.TimeMode, p.Minutes, p.IdlePauseMinutes, p.IdleThresholdKBPerMin, p.DataMB, p.DownKbps, p.UpKbps, p.PriceHTG))
	if err != nil {
		return Plan{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE sites SET config_rev = config_rev + 1 WHERE organization_id = $1::uuid`, user.OrganizationID); err != nil {
		return Plan{}, err
	}
	if err := audit(ctx, tx, user, "plan.update", "plan:"+p.ID, p); err != nil {
		return Plan{}, err
	}
	return p, tx.Commit(ctx)
}

// Batch is a set of tickets created, and printed, together.
type Batch struct {
	ID         string    `json:"id"`
	SiteID     string    `json:"site_id"`
	PlanID     string    `json:"plan_id"`
	Count      int       `json:"count"`
	PriceHTG   int       `json:"price_htg"`
	ValidUntil time.Time `json:"valid_until"`
	CreatedAt  time.Time `json:"created_at"`
	Codes      []string  `json:"codes"`
}

// CreateBatch creates count tickets of a plan for a site, both of the user's
// organization, valid until validUntil. The tickets copy the plan's limits
// and price. It returns ErrNotFound for an unknown site, and ErrNoPlan for an
// unknown plan.
//
// The tickets get the next revs of the site. Raising the site's tickets_rev
// locks its row until the commit, so the transactions that change the
// tickets of a site take their revs one after the other, and a gateway that
// synced up to a rev never misses a lower one (section 5).
func (s *Store) CreateBatch(ctx context.Context, user User, siteID, planID string, count int, validUntil time.Time) (Batch, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Batch{}, err
	}
	defer tx.Rollback(ctx)
	p, err := scanPlan(tx.QueryRow(ctx, `SELECT `+planColumns+` FROM plans
		WHERE id = $1::uuid AND organization_id = $2::uuid AND archived_at IS NULL`, planID, user.OrganizationID))
	if err != nil {
		return Batch{}, err
	}
	var lastRev int64
	err = tx.QueryRow(ctx, `UPDATE sites SET tickets_rev = tickets_rev + $3
		WHERE id = $1::uuid AND organization_id = $2::uuid RETURNING tickets_rev`, siteID, user.OrganizationID, count).Scan(&lastRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return Batch{}, ErrNotFound
	}
	if err != nil {
		return Batch{}, err
	}
	b := Batch{SiteID: siteID, PlanID: planID, Count: count, PriceHTG: p.PriceHTG, ValidUntil: validUntil}
	if err := tx.QueryRow(ctx, `INSERT INTO ticket_batches (site_id, plan_id, count, created_by)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid) RETURNING id::text, created_at`, siteID, planID, count, user.ID).Scan(&b.ID, &b.CreatedAt); err != nil {
		return Batch{}, err
	}

	// Codes are unique across sites: draw new ones for those already taken.
	b.Codes = make([]string, count)
	revs := make([]int64, count)
	todo := make([]int, count)
	for i := range count {
		revs[i] = lastRev - int64(count) + 1 + int64(i)
		todo[i] = i
	}
	for attempt := 0; len(todo) > 0; attempt++ {
		if attempt == 10 {
			return Batch{}, errors.New("could not draw unused ticket codes")
		}
		codes, codeRevs := make([]string, len(todo)), make([]int64, len(todo))
		for j, i := range todo {
			b.Codes[i] = protocol.NewCode(8)
			codes[j], codeRevs[j] = b.Codes[i], revs[i]
		}
		rows, err := tx.Query(ctx, `INSERT INTO tickets (code, rev, batch_id, site_id, time_mode, minutes, idle_pause_minutes,
				idle_threshold_kb_per_min, data_mb, down_kbps, up_kbps, price_htg, valid_until)
			SELECT u.code, u.rev, $3::uuid, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13
			FROM unnest($1::text[], $2::bigint[]) AS u(code, rev)
			ON CONFLICT (code) DO NOTHING RETURNING code`,
			codes, codeRevs, b.ID, siteID, p.TimeMode, p.Minutes, p.IdlePauseMinutes, p.IdleThresholdKBPerMin,
			p.DataMB, p.DownKbps, p.UpKbps, p.PriceHTG, validUntil)
		if err != nil {
			return Batch{}, err
		}
		inserted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return Batch{}, err
		}
		done := make(map[string]bool, len(inserted))
		for _, code := range inserted {
			done[code] = true
		}
		var again []int
		for _, i := range todo {
			if !done[b.Codes[i]] {
				again = append(again, i)
			}
		}
		todo = again
	}
	if err := audit(ctx, tx, user, "ticket_batch.create", "ticket_batch:"+b.ID, map[string]any{
		"site_id": siteID, "plan_id": planID, "count": count, "price_htg": p.PriceHTG, "valid_until": validUntil,
	}); err != nil {
		return Batch{}, err
	}
	return b, tx.Commit(ctx)
}

// Ticket is a ticket as the API shows it.
type Ticket struct {
	Code                  string     `json:"code"`
	SiteID                string     `json:"site_id"`
	BatchID               string     `json:"batch_id"`
	TimeMode              string     `json:"time_mode"`
	Minutes               int        `json:"minutes"`
	IdlePauseMinutes      int        `json:"idle_pause_minutes"`
	IdleThresholdKBPerMin int        `json:"idle_threshold_kb_per_min"`
	DataMB                int        `json:"data_mb"`
	DownKbps              int        `json:"down_kbps"`
	UpKbps                int        `json:"up_kbps"`
	PriceHTG              int        `json:"price_htg"`
	ValidUntil            time.Time  `json:"valid_until"`
	ActivatedAt           *time.Time `json:"activated_at"`
	BytesUsed             int64      `json:"bytes_used"`
	SecondsUsed           int64      `json:"seconds_used"`
	RevokedAt             *time.Time `json:"revoked_at"`
	Rev                   int64      `json:"rev"`
	CreatedAt             time.Time  `json:"created_at"`
}

const ticketColumns = `t.code, t.site_id::text, t.batch_id::text, t.time_mode, t.minutes, t.idle_pause_minutes,
	t.idle_threshold_kb_per_min, t.data_mb, t.down_kbps, t.up_kbps, t.price_htg, t.valid_until,
	t.activated_at, t.bytes_used, t.seconds_used, t.revoked_at, t.rev, t.created_at`

// fields are where the columns of ticketColumns go.
func (t *Ticket) fields() []any {
	return []any{&t.Code, &t.SiteID, &t.BatchID, &t.TimeMode, &t.Minutes, &t.IdlePauseMinutes,
		&t.IdleThresholdKBPerMin, &t.DataMB, &t.DownKbps, &t.UpKbps, &t.PriceHTG, &t.ValidUntil,
		&t.ActivatedAt, &t.BytesUsed, &t.SecondsUsed, &t.RevokedAt, &t.Rev, &t.CreatedAt}
}

func scanTicket(row pgx.Row) (Ticket, error) {
	var t Ticket
	err := row.Scan(t.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, ErrNotFound
	}
	return t, err
}

// state returns what decides whether the ticket is finished, with its use
// on every gateway.
func (t Ticket) state() protocol.TicketState {
	st := protocol.TicketState{TimeMode: t.TimeMode, Minutes: t.Minutes, DataMB: t.DataMB, ValidUntil: t.ValidUntil,
		Revoked: t.RevokedAt != nil, BytesUsed: t.BytesUsed, SecondsUsed: t.SecondsUsed}
	if t.ActivatedAt != nil {
		st.ActivatedAt = *t.ActivatedAt
	}
	return st
}

// Ticket returns the ticket of the organization with the given code, or
// ErrNotFound.
func (s *Store) Ticket(ctx context.Context, organizationID, code string) (Ticket, error) {
	return scanTicket(s.pool.QueryRow(ctx, `SELECT `+ticketColumns+` FROM tickets t JOIN sites s ON s.id = t.site_id
		WHERE t.code = $1 AND s.organization_id = $2::uuid`, code, organizationID))
}

// RevokeTicket revokes a ticket of the user's organization, under a new rev
// of its site, so that its gateways learn it. It returns ErrNotFound, or
// ErrTicketRevoked if the ticket already is.
func (s *Store) RevokeTicket(ctx context.Context, user User, code string, now time.Time) (Ticket, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Ticket{}, err
	}
	defer tx.Rollback(ctx)
	t, err := scanTicket(tx.QueryRow(ctx, `SELECT `+ticketColumns+` FROM tickets t JOIN sites s ON s.id = t.site_id
		WHERE t.code = $1 AND s.organization_id = $2::uuid`, code, user.OrganizationID))
	if err != nil {
		return Ticket{}, err
	}
	if t.RevokedAt != nil {
		return Ticket{}, ErrTicketRevoked
	}
	// The site's row first, like CreateBatch, then the ticket's.
	var rev int64
	if err := tx.QueryRow(ctx, `UPDATE sites SET tickets_rev = tickets_rev + 1 WHERE id = $1::uuid RETURNING tickets_rev`,
		t.SiteID).Scan(&rev); err != nil {
		return Ticket{}, err
	}
	t, err = scanTicket(tx.QueryRow(ctx, `UPDATE tickets t SET revoked_at = $2, rev = $3
		WHERE t.code = $1 AND t.revoked_at IS NULL RETURNING `+ticketColumns, code, now, rev))
	if errors.Is(err, ErrNotFound) {
		return Ticket{}, ErrTicketRevoked // revoked since the SELECT
	}
	if err != nil {
		return Ticket{}, err
	}
	if err := audit(ctx, tx, user, "ticket.revoke", "ticket:"+code, map[string]any{"site_id": t.SiteID}); err != nil {
		return Ticket{}, err
	}
	return t, tx.Commit(ctx)
}

// SyncTicket is a ticket as tickets.sync sends it, with its rev and what
// decides whether it is finished.
type SyncTicket struct {
	Rev    int64
	Ticket protocol.Ticket
	State  protocol.TicketState
}

// TicketsPage returns up to limit tickets of the site whose rev is above
// afterRev, by rev, as the gateway gatewayID gets them: with the use of each
// ticket on the site's other gateways, and their latest login (section 4.4).
func (s *Store) TicketsPage(ctx context.Context, siteID, gatewayID string, afterRev int64, limit int) ([]SyncTicket, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+ticketColumns+`, coalesce(o.bytes, 0), coalesce(o.seconds, 0), o.last_started
		FROM tickets t LEFT JOIN LATERAL (
			SELECT sum(s.bytes_up + s.bytes_down)::bigint AS bytes, sum(s.seconds)::bigint AS seconds, max(s.started_at) AS last_started
			FROM sessions s WHERE s.ticket_id = t.id AND s.gateway_id <> $4::uuid) o ON true
		WHERE t.site_id = $1::uuid AND t.rev > $2 ORDER BY t.rev LIMIT $3`, siteID, afterRev, limit, gatewayID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SyncTicket, error) {
		var t Ticket
		var bytesElsewhere, secondsElsewhere int64
		var replacedAt *time.Time
		if err := row.Scan(append(t.fields(), &bytesElsewhere, &secondsElsewhere, &replacedAt)...); err != nil {
			return SyncTicket{}, err
		}
		return SyncTicket{
			Rev: t.Rev,
			Ticket: protocol.Ticket{
				Code: t.Code, TimeMode: t.TimeMode, Minutes: t.Minutes, IdlePauseMinutes: t.IdlePauseMinutes,
				IdleThresholdKBPerMin: t.IdleThresholdKBPerMin, DataMB: t.DataMB, DownKbps: t.DownKbps, UpKbps: t.UpKbps,
				ValidUntil: t.ValidUntil, Revoked: t.RevokedAt != nil, ActivatedAt: t.ActivatedAt,
				BytesElsewhere: bytesElsewhere, SecondsElsewhere: secondsElsewhere, ReplacedAt: replacedAt,
			},
			State: t.state(),
		}, nil
	})
}

// GatewayTicketsAck records the rev of the last tickets.sync the gateway
// stored.
func (s *Store) GatewayTicketsAck(ctx context.Context, id string, rev int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateways SET tickets_rev = $2 WHERE id = $1::uuid`, id, rev)
	return err
}
