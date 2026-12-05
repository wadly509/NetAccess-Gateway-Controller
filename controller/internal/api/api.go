// Package api serves the controller's HTTP API.
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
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
}

const (
	sessionCookie = "netaccess_session"
	sessionTTL    = 7 * 24 * time.Hour
)

// Each IP may fail to log in maxFailures times per failureWindow, which makes
// guessing passwords impractical.
const (
	maxFailures   = 5
	failureWindow = time.Minute
)

// dummyHash is checked when the email is unknown, so that the answer takes as
// long as for a wrong password and does not tell which emails exist.
var dummyHash = auth.HashPassword("dummy password")

type Server struct {
	store Store
	now   func() time.Time
	mux   *http.ServeMux

	mu       sync.Mutex
	failures map[netip.Addr][]time.Time // recent failed logins per IP
}

func New(st Store) *Server {
	s := &Server{store: st, now: time.Now, mux: http.NewServeMux(), failures: map[netip.Addr][]time.Time{}}
	s.mux.HandleFunc("GET /healthz", s.healthz)
	s.mux.HandleFunc("POST /v1/login", s.login)
	s.mux.HandleFunc("GET /v1/me", s.me)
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
	attempt, ok := s.countAttempt(ip)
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
	token := make([]byte, 32)
	rand.Read(token)
	value := base64.RawURLEncoding.EncodeToString(token)
	expires := s.now().Add(sessionTTL)
	if err := s.store.StartUserSession(r.Context(), user.ID, hashToken(value), expires, ip.String()); err != nil {
		s.internalError(w, "login", err)
		return
	}
	s.forgetAttempt(ip, attempt)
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

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	user, err := s.store.SessionUser(r.Context(), hashToken(c.Value), s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	if err != nil {
		s.internalError(w, "me", err)
		return
	}
	writeJSON(w, http.StatusOK, userJSON(user))
}

// countAttempt counts a login attempt from ip as a failure until it succeeds,
// and reports false, without counting it, if ip already has maxFailures within
// failureWindow. Checking and counting under one lock keeps parallel requests
// from getting past the limit.
func (s *Server) countAttempt(ip netip.Addr) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	recent := s.failures[ip][:0]
	for _, t := range s.failures[ip] {
		if now.Sub(t) < failureWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= maxFailures {
		s.failures[ip] = recent
		return time.Time{}, false
	}
	s.failures[ip] = append(recent, now)
	return now, true
}

// forgetAttempt removes an attempt counted by countAttempt.
func (s *Server) forgetAttempt(ip netip.Addr, attempt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	failures := s.failures[ip]
	for i, t := range failures {
		if t.Equal(attempt) {
			failures = append(failures[:i], failures[i+1:]...)
			break
		}
	}
	if len(failures) == 0 {
		delete(s.failures, ip)
	} else {
		s.failures[ip] = failures
	}
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	log.Printf("api: %s: %v", what, err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// hashToken returns what the database keeps of a session cookie.
func hashToken(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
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
