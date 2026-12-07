package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrRevoked is returned when revoking a gateway that already is.
var ErrRevoked = errors.New("gateway already revoked")

// Site is a place with one or more gateways.
type Site struct {
	ID   string
	Name string
}

// Gateway is a gateway as the dashboard shows it.
type Gateway struct {
	ID                string
	SiteID            string
	Name              string
	Status            string // pending, active or revoked
	AdoptionExpiresAt *time.Time
	Version           string
	Hostname          string
	WANMAC            string
	LastSeenAt        *time.Time
	ClockSkewMS       *int64
	LastHeartbeat     json.RawMessage
	TicketsRev        int64 // last tickets.sync the gateway stored
	SiteTicketsRev    int64 // last rev of the site's tickets
	AdoptedAt         *time.Time
	RevokedAt         *time.Time
}

// CreateSite creates a site in the user's organization.
func (s *Store) CreateSite(ctx context.Context, user User, name string) (Site, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Site{}, err
	}
	defer tx.Rollback(ctx)
	site := Site{Name: name}
	if err := tx.QueryRow(ctx, `INSERT INTO sites (organization_id, name) VALUES ($1::uuid, $2) RETURNING id::text`,
		user.OrganizationID, name).Scan(&site.ID); err != nil {
		return Site{}, err
	}
	if err := audit(ctx, tx, user, "site.create", "site:"+site.ID, map[string]any{"name": name}); err != nil {
		return Site{}, err
	}
	return site, tx.Commit(ctx)
}

// AddGateway adds a pending gateway to a site of the user's organization. It
// can adopt the controller with the code whose hash is codeHash until expires.
func (s *Store) AddGateway(ctx context.Context, user User, siteID, name string, codeHash []byte, expires time.Time) (Gateway, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Gateway{}, err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO gateways (site_id, name, status, adoption_code_hash, adoption_expires_at)
		SELECT id, $3, 'pending', $4, $5 FROM sites WHERE id = $1::uuid AND organization_id = $2::uuid
		RETURNING id::text`, siteID, user.OrganizationID, name, codeHash, expires).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Gateway{}, ErrNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	if err := audit(ctx, tx, user, "gateway.add", "gateway:"+id, map[string]any{"site_id": siteID, "name": name}); err != nil {
		return Gateway{}, err
	}
	g, err := scanGateway(tx.QueryRow(ctx, `SELECT `+gatewayColumns+` FROM gateways g WHERE g.id = $1::uuid`, id))
	if err != nil {
		return Gateway{}, err
	}
	return g, tx.Commit(ctx)
}

// Gateway returns a gateway of the organization, or ErrNotFound.
func (s *Store) Gateway(ctx context.Context, organizationID, id string) (Gateway, error) {
	return scanGateway(s.pool.QueryRow(ctx, `SELECT `+gatewayColumns+`
		FROM gateways g JOIN sites s ON s.id = g.site_id
		WHERE g.id = $1::uuid AND s.organization_id = $2::uuid`, id, organizationID))
}

// RevokeGateway revokes a gateway of the user's organization: its adoption
// code, if it is still pending, stops working. Its token stays, so that the
// controller can tell the gateway it was revoked when it connects again
// (section 2.3).
func (s *Store) RevokeGateway(ctx context.Context, user User, id string, now time.Time) (Gateway, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Gateway{}, err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT g.status FROM gateways g JOIN sites s ON s.id = g.site_id
		WHERE g.id = $1::uuid AND s.organization_id = $2::uuid FOR UPDATE OF g`, id, user.OrganizationID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Gateway{}, ErrNotFound
	}
	if err != nil {
		return Gateway{}, err
	}
	if status == "revoked" {
		return Gateway{}, ErrRevoked
	}
	g, err := scanGateway(tx.QueryRow(ctx, `UPDATE gateways g SET status = 'revoked', revoked_at = $2,
		adoption_code_hash = NULL, adoption_expires_at = NULL
		WHERE g.id = $1::uuid RETURNING `+gatewayColumns, id, now))
	if err != nil {
		return Gateway{}, err
	}
	if err := audit(ctx, tx, user, "gateway.revoke", "gateway:"+id, map[string]any{"previous_status": status}); err != nil {
		return Gateway{}, err
	}
	return g, tx.Commit(ctx)
}

// Adoption is what a gateway learns when it adopts the controller.
type Adoption struct {
	GatewayID string
	SiteName  string
}

// Adopt turns the pending gateway whose adoption code has the hash codeHash
// into an active one with the token whose hash is tokenHash. It returns
// ErrNotFound if the code is unknown, already used or expired.
func (s *Store) Adopt(ctx context.Context, codeHash, tokenHash []byte, version, hostname, wanMAC string, now time.Time) (Adoption, error) {
	var a Adoption
	err := s.pool.QueryRow(ctx, `UPDATE gateways g SET status = 'active', token_hash = $2,
			adoption_code_hash = NULL, adoption_expires_at = NULL, adopted_at = $3,
			version = $4, hostname = $5, wan_mac = NULLIF($6, '')::macaddr
		FROM sites s
		WHERE s.id = g.site_id AND g.adoption_code_hash = $1 AND g.status = 'pending' AND g.adoption_expires_at > $3
		RETURNING g.id::text, s.name`, codeHash, tokenHash, now, version, hostname, wanMAC).Scan(&a.GatewayID, &a.SiteName)
	if errors.Is(err, pgx.ErrNoRows) {
		return Adoption{}, ErrNotFound
	}
	return a, err
}

// GatewayAuth is the gateway a token belongs to.
type GatewayAuth struct {
	ID      string
	SiteID  string
	Revoked bool
}

// GatewayByToken returns the active or revoked gateway whose token has the
// hash tokenHash, or ErrNotFound.
func (s *Store) GatewayByToken(ctx context.Context, tokenHash []byte) (GatewayAuth, error) {
	var g GatewayAuth
	err := s.pool.QueryRow(ctx, `SELECT id::text, site_id::text, status = 'revoked' FROM gateways WHERE token_hash = $1`,
		tokenHash).Scan(&g.ID, &g.SiteID, &g.Revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return GatewayAuth{}, ErrNotFound
	}
	return g, err
}

// Hello is what a gateway's hello brings back.
type Hello struct {
	LastEventSeq   int64 // last outbox event stored for the gateway
	SiteTicketsRev int64 // last rev of the site's tickets
}

// GatewayHello records the hello of an active gateway, which has the tickets
// up to ticketsRev. It returns ErrNotFound if the gateway is no longer active.
//
// The site's tickets_rev rises to ticketsRev if it is lower, which happens
// when the database was restored from a backup older than the gateway's last
// sync: new tickets then get revs the gateway does not have yet.
func (s *Store) GatewayHello(ctx context.Context, id, version string, clockSkewMS int64, now time.Time, ticketsRev int64) (Hello, error) {
	var h Hello
	err := s.pool.QueryRow(ctx, `WITH g AS (
			UPDATE gateways SET version = $2, clock_skew_ms = $3, last_seen_at = $4, tickets_rev = $5
			WHERE id = $1::uuid AND status = 'active' RETURNING site_id, last_event_seq)
		UPDATE sites s SET tickets_rev = greatest(s.tickets_rev, $5) FROM g WHERE s.id = g.site_id
		RETURNING g.last_event_seq, s.tickets_rev`, id, version, clockSkewMS, now, ticketsRev).Scan(&h.LastEventSeq, &h.SiteTicketsRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return Hello{}, ErrNotFound
	}
	return h, err
}

// GatewayHeartbeat keeps the latest heartbeat of a gateway, for the
// dashboard, and the gateway's clock skew it gives (section 4.5).
func (s *Store) GatewayHeartbeat(ctx context.Context, id string, data []byte, clockSkewMS int64, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateways SET last_heartbeat = $2, clock_skew_ms = $3, last_seen_at = $4 WHERE id = $1::uuid`,
		id, data, clockSkewMS, now)
	return err
}

const gatewayColumns = `g.id::text, g.site_id::text, g.name, g.status, g.adoption_expires_at,
	coalesce(g.version, ''), coalesce(g.hostname, ''), coalesce(g.wan_mac::text, ''),
	g.last_seen_at, g.clock_skew_ms, g.last_heartbeat, g.tickets_rev,
	(SELECT tickets_rev FROM sites WHERE id = g.site_id), g.adopted_at, g.revoked_at`

func scanGateway(row pgx.Row) (Gateway, error) {
	var g Gateway
	err := row.Scan(&g.ID, &g.SiteID, &g.Name, &g.Status, &g.AdoptionExpiresAt,
		&g.Version, &g.Hostname, &g.WANMAC,
		&g.LastSeenAt, &g.ClockSkewMS, &g.LastHeartbeat, &g.TicketsRev, &g.SiteTicketsRev, &g.AdoptedAt, &g.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Gateway{}, ErrNotFound
	}
	return g, err
}

// audit records a user's action, in the transaction of the action. details
// is stored as JSON.
func audit(ctx context.Context, tx pgx.Tx, user User, action, target string, details any) error {
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (user_id, action, target, details) VALUES ($1::uuid, $2, $3, $4)`,
		user.ID, action, target, details)
	return err
}
