package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

const (
	// A ticket is valid for defaultValidity unless its batch says otherwise
	// (section 4.7).
	defaultValidity = 90 * 24 * time.Hour
	maxBatch        = 10000
	// A plan lasts at most a year.
	maxMinutes  = 366 * 24 * 60
	maxBodySize = 64 << 10
)

// badRequest is an error the API answers with 400.
type badRequest string

func (b badRequest) Error() string { return string(b) }

// strictJSON decodes a JSON body into v, and refuses fields v does not have,
// so that a misspelled field is not silently ignored.
func strictJSON(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return badRequest("body: " + err.Error())
	}
	return nil
}

func checkPlan(p store.Plan) error {
	switch {
	case p.Name == "":
		return badRequest("name is required")
	case p.TimeMode != protocol.TimeModeContinuous && p.TimeMode != protocol.TimeModeUsage:
		return badRequest(`time_mode must be "continuous" or "usage"`)
	case p.Minutes <= 0 || p.Minutes > maxMinutes:
		return badRequest(fmt.Sprintf("minutes must be from 1 to %d", maxMinutes))
	case p.IdlePauseMinutes < 0 || p.IdleThresholdKBPerMin < 0 || p.DataMB < 0 || p.DownKbps < 0 || p.UpKbps < 0 || p.PriceHTG < 0:
		return badRequest("idle_pause_minutes, idle_threshold_kb_per_min, data_mb, down_kbps, up_kbps and price_htg cannot be negative")
	}
	return nil
}

// writeBadRequest answers a badRequest with 400, and reports whether err was one.
func writeBadRequest(w http.ResponseWriter, err error) bool {
	var bad badRequest
	if errors.As(err, &bad) {
		writeError(w, http.StatusBadRequest, bad.Error())
		return true
	}
	return false
}

func (s *Server) createPlan(w http.ResponseWriter, r *http.Request, user store.User) {
	// The defaults of section 5.
	p := store.Plan{TimeMode: protocol.TimeModeContinuous, IdlePauseMinutes: 5, IdleThresholdKBPerMin: 20}
	err := strictJSON(http.MaxBytesReader(w, r.Body, maxBodySize), &p)
	p.Name = strings.TrimSpace(p.Name)
	if err == nil {
		err = checkPlan(p)
	}
	if writeBadRequest(w, err) {
		return
	}
	p, err = s.store.CreatePlan(r.Context(), user, p)
	if err != nil {
		s.internalError(w, "create plan", err)
		return
	}
	s.hub.PlansChanged()
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) plans(w http.ResponseWriter, r *http.Request, user store.User) {
	plans, err := s.store.Plans(r.Context(), user.OrganizationID)
	if err != nil {
		s.internalError(w, "plans", err)
		return
	}
	if plans == nil {
		plans = []store.Plan{}
	}
	writeJSON(w, http.StatusOK, plans)
}

// updatePlan changes the fields of a plan the body gives. Tickets already
// created keep their limits and price.
func (s *Server) updatePlan(w http.ResponseWriter, r *http.Request, user store.User) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such plan")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodySize))
	if err != nil {
		writeError(w, http.StatusBadRequest, "body: "+err.Error())
		return
	}
	p, err := s.store.UpdatePlan(r.Context(), user, id, func(p *store.Plan) error {
		id, created := p.ID, p.CreatedAt
		if err := strictJSON(bytes.NewReader(body), p); err != nil {
			return err
		}
		p.ID, p.CreatedAt, p.Name = id, created, strings.TrimSpace(p.Name)
		return checkPlan(*p)
	})
	switch {
	case errors.Is(err, store.ErrNoPlan):
		writeError(w, http.StatusNotFound, "no such plan")
	case writeBadRequest(w, err):
	case err != nil:
		s.internalError(w, "update plan", err)
	default:
		s.hub.PlansChanged()
		writeJSON(w, http.StatusOK, p)
	}
}

// createBatch creates tickets of a plan for a site, and sends them at once to
// the site's connected gateways.
func (s *Server) createBatch(w http.ResponseWriter, r *http.Request, user store.User) {
	siteID := r.PathValue("id")
	if !uuidRE.MatchString(siteID) {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	var req struct {
		PlanID     string     `json:"plan_id"`
		Count      int        `json:"count"`
		ValidUntil *time.Time `json:"valid_until"`
	}
	err := strictJSON(http.MaxBytesReader(w, r.Body, maxBodySize), &req)
	switch {
	case err != nil:
	case !uuidRE.MatchString(req.PlanID):
		err = badRequest("plan_id must be the id of a plan")
	case req.Count < 1 || req.Count > maxBatch:
		err = badRequest(fmt.Sprintf("count must be from 1 to %d", maxBatch))
	case req.ValidUntil != nil && !req.ValidUntil.After(s.now()):
		err = badRequest("valid_until must be in the future")
	}
	if writeBadRequest(w, err) {
		return
	}
	validUntil := s.now().Add(defaultValidity).Truncate(time.Second)
	if req.ValidUntil != nil {
		validUntil = *req.ValidUntil
	}
	b, err := s.newBatch(r.Context(), user, siteID, req.PlanID, req.Count, validUntil)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such site")
		return
	case errors.Is(err, store.ErrNoPlan):
		writeError(w, http.StatusBadRequest, "no such plan")
		return
	case err != nil:
		s.internalError(w, "create ticket batch", err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

// newBatch creates a ticket batch, and sends its tickets at once to the
// site's connected gateways. The API and the dashboard create batches with it.
func (s *Server) newBatch(ctx context.Context, user store.User, siteID, planID string, count int, validUntil time.Time) (store.Batch, error) {
	b, err := s.store.CreateBatch(ctx, user, siteID, planID, count, validUntil)
	if err != nil {
		return store.Batch{}, err
	}
	s.hub.TicketsChanged(siteID)
	log.Printf("api: %s created %d tickets for site %s (batch %s)", user.Email, b.Count, siteID, b.ID)
	return b, nil
}

// ticketCode is the code in the path, however it was typed.
func ticketCode(r *http.Request) string {
	return normalizeCode(r.PathValue("code"))
}

// normalizeCode returns a ticket code as stored, however it was typed.
func normalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
}

func (s *Server) ticket(w http.ResponseWriter, r *http.Request, user store.User) {
	t, err := s.store.Ticket(r.Context(), user.OrganizationID, ticketCode(r))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such ticket")
		return
	}
	if err != nil {
		s.internalError(w, "ticket", err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// ticketSessions lists the sessions of a ticket, on every gateway of its site,
// as their reports arrived.
func (s *Server) ticketSessions(w http.ResponseWriter, r *http.Request, user store.User) {
	sessions, err := s.store.TicketSessions(r.Context(), user.OrganizationID, ticketCode(r))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such ticket")
		return
	}
	if err != nil {
		s.internalError(w, "ticket sessions", err)
		return
	}
	if sessions == nil {
		sessions = []store.Session{}
	}
	writeJSON(w, http.StatusOK, sessions)
}

// revokeTicket revokes a ticket. The site's gateways end its session and
// refuse it once they get it.
func (s *Server) revokeTicket(w http.ResponseWriter, r *http.Request, user store.User) {
	t, err := s.cancelTicket(r.Context(), user, ticketCode(r))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such ticket")
		return
	case errors.Is(err, store.ErrTicketRevoked):
		writeError(w, http.StatusConflict, "ticket already revoked")
		return
	case err != nil:
		s.internalError(w, "revoke ticket", err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// cancelTicket revokes a ticket, and tells the site's connected gateways at
// once. The API and the dashboard revoke tickets with it.
func (s *Server) cancelTicket(ctx context.Context, user store.User, code string) (store.Ticket, error) {
	t, err := s.store.RevokeTicket(ctx, user, code, s.now())
	if err != nil {
		return store.Ticket{}, err
	}
	s.hub.TicketsChanged(t.SiteID)
	log.Printf("api: ticket %s revoked by %s", t.Code, user.Email)
	return t, nil
}
