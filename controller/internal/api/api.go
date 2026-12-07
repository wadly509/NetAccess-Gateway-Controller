// Package api serves the controller's HTTP API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
)

// Store is the data the API reads and writes. *store.Store implements it.
type Store interface {
	Ping(ctx context.Context) error
	UserByEmail(ctx context.Context, email string) (store.User, error)
	StartUserSession(ctx context.Context, userID string, tokenHash []byte, expires time.Time, ip string) error
	SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (store.User, error)
	CreateSite(ctx context.Context, user store.User, name string) (store.Site, error)
	AddGateway(ctx context.Context, user store.User, siteID, name string, codeHash []byte, expires time.Time) (store.Gateway, error)
	Gateway(ctx context.Context, organizationID, id string) (store.Gateway, error)
	RevokeGateway(ctx context.Context, user store.User, id string, now time.Time) (store.Gateway, error)
	Adopt(ctx context.Context, codeHash, tokenHash []byte, version, hostname, wanMAC string, now time.Time) (store.Adoption, error)
	CreatePlan(ctx context.Context, user store.User, p store.Plan) (store.Plan, error)
	Plans(ctx context.Context, organizationID string) ([]store.Plan, error)
	UpdatePlan(ctx context.Context, user store.User, id string, change func(*store.Plan) error) (store.Plan, error)
	CreateBatch(ctx context.Context, user store.User, siteID, planID string, count int, validUntil time.Time) (store.Batch, error)
	Ticket(ctx context.Context, organizationID, code string) (store.Ticket, error)
	RevokeTicket(ctx context.Context, user store.User, code string, now time.Time) (store.Ticket, error)
	TicketSessions(ctx context.Context, organizationID, code string) ([]store.Session, error)
}

// Hub serves the gateways' WebSocket. *hub.Hub implements it.
type Hub interface {
	http.Handler
	Online(id string) bool
	Revoke(id string)
	TicketsChanged(siteID string)
}

const (
	sessionCookie = "netaccess_session"
	sessionTTL    = 7 * 24 * time.Hour
)

// Each IP may fail to log in, or to adopt the controller, maxFailures times
// per failureWindow, which makes guessing passwords and adoption codes
// impractical.
const (
	maxFailures   = 5
	failureWindow = time.Minute
)

// dummyHash is checked when the email is unknown, so that the answer takes as
// long as for a wrong password and does not tell which emails exist.
var dummyHash = auth.HashPassword("dummy password")

// Controller tells gateways how to reach and check the controller.
type Controller struct {
	URL string // e.g. https://192.168.1.10
	Pin string // pin of the controller's own certificate; empty with Let's Encrypt
}

type Server struct {
	store Store
	hub   Hub
	ctrl  Controller
	now   func() time.Time
	mux   *http.ServeMux

	logins    *limiter // failed logins
	adoptions *limiter // unknown adoption codes
}

func New(st Store, h Hub, ctrl Controller) *Server {
	s := &Server{store: st, hub: h, ctrl: ctrl, now: time.Now, mux: http.NewServeMux()}
	s.logins = newLimiter(func() time.Time { return s.now() })
	s.adoptions = newLimiter(func() time.Time { return s.now() })
	s.mux.HandleFunc("GET /healthz", s.healthz)
	s.mux.HandleFunc("POST /v1/login", s.login)
	s.mux.HandleFunc("GET /v1/me", s.withUser(s.me, "owner", "admin", "seller"))
	s.mux.HandleFunc("POST /v1/sites", s.withUser(s.createSite, "owner", "admin"))
	s.mux.HandleFunc("POST /v1/sites/{id}/gateways", s.withUser(s.addGateway, "owner", "admin"))
	s.mux.HandleFunc("GET /v1/gateways/{id}", s.withUser(s.gateway, "owner", "admin", "seller"))
	s.mux.HandleFunc("POST /v1/gateways/{id}/revoke", s.withUser(s.revokeGateway, "owner", "admin"))
	s.mux.HandleFunc("POST /v1/plans", s.withUser(s.createPlan, "owner", "admin"))
	s.mux.HandleFunc("GET /v1/plans", s.withUser(s.plans, "owner", "admin", "seller"))
	s.mux.HandleFunc("PATCH /v1/plans/{id}", s.withUser(s.updatePlan, "owner", "admin"))
	s.mux.HandleFunc("POST /v1/sites/{id}/ticket-batches", s.withUser(s.createBatch, "owner", "admin", "seller"))
	s.mux.HandleFunc("GET /v1/tickets/{code}", s.withUser(s.ticket, "owner", "admin", "seller"))
	s.mux.HandleFunc("POST /v1/tickets/{code}/revoke", s.withUser(s.revokeTicket, "owner", "admin"))
	s.mux.HandleFunc("GET /v1/tickets/{code}/sessions", s.withUser(s.ticketSessions, "owner", "admin", "seller"))
	s.mux.HandleFunc("POST /v1/adopt", s.adopt)
	s.mux.Handle("GET /v1/gateway/ws", h)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		log.Printf("api: healthz: %v", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok\n"))
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip, err := clientIP(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "body must be JSON with email and password")
		return
	}
	attempt, ok := s.logins.countAttempt(ip)
	if !ok {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "too many failed logins, wait a minute")
		return
	}
	user, err := s.store.UserByEmail(r.Context(), req.Email)
	if errors.Is(err, store.ErrNotFound) {
		auth.CheckPassword(dummyHash, req.Password)
		writeError(w, http.StatusUnauthorized, "wrong email or password")
		return
	}
	if err != nil {
		s.internalError(w, "login", err)
		return
	}
	ok, err = auth.CheckPassword(user.PasswordHash, req.Password)
	if err != nil {
		s.internalError(w, "login", err)
		return
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "wrong email or password")
		return
	}
	value := auth.NewToken()
	expires := s.now().Add(sessionTTL)
	if err := s.store.StartUserSession(r.Context(), user.ID, auth.HashToken(value), expires, ip.String()); err != nil {
		s.internalError(w, "login", err)
		return
	}
	s.logins.forgetAttempt(ip, attempt)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, userJSON(user))
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, user store.User) {
	writeJSON(w, http.StatusOK, userJSON(user))
}

// withUser serves h to logged-in users with one of the given roles.
func (s *Server) withUser(h func(http.ResponseWriter, *http.Request, store.User), roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		user, err := s.store.SessionUser(r.Context(), auth.HashToken(c.Value), s.now())
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		if err != nil {
			s.internalError(w, r.URL.Path, err)
			return
		}
		if !slices.Contains(roles, user.Role) {
			writeError(w, http.StatusForbidden, "your role cannot do this")
			return
		}
		h(w, r, user)
	}
}

// limiter allows each IP maxFailures failed attempts per failureWindow.
type limiter struct {
	now func() time.Time

	mu       sync.Mutex
	failures map[netip.Addr][]time.Time // recent failures per IP
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, failures: map[netip.Addr][]time.Time{}}
}

// countAttempt counts an attempt from ip as a failure until it succeeds, and
// reports false, without counting it, if ip already has maxFailures within
// failureWindow. Checking and counting under one lock keeps parallel requests
// from getting past the limit.
func (l *limiter) countAttempt(ip netip.Addr) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	recent := l.failures[ip][:0]
	for _, t := range l.failures[ip] {
		if now.Sub(t) < failureWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxFailures {
		l.failures[ip] = recent
		return time.Time{}, false
	}
	l.failures[ip] = append(recent, now)
	return now, true
}

// forgetAttempt removes an attempt counted by countAttempt.
func (l *limiter) forgetAttempt(ip netip.Addr, attempt time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	failures := l.failures[ip]
	for i, t := range failures {
		if t.Equal(attempt) {
			failures = append(failures[:i], failures[i+1:]...)
			break
		}
	}
	if len(failures) == 0 {
		delete(l.failures, ip)
	} else {
		l.failures[ip] = failures
	}
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	log.Printf("api: %s: %v", what, err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func clientIP(r *http.Request) (netip.Addr, error) {
	addrPort, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrPort.Addr().Unmap(), nil
}

type userResponse struct {
	Email          string `json:"email"`
	Role           string `json:"role"`
	OrganizationID string `json:"organization_id"`
}

func userJSON(u store.User) userResponse {
	return userResponse{Email: u.Email, Role: u.Role, OrganizationID: u.OrganizationID}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
