package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
)

type fakeStore struct {
	pingErr  error
	users    map[string]store.User // by email
	sessions map[string]string     // token hash -> email
	logins   int
}

func (f *fakeStore) Ping(context.Context) error { return f.pingErr }

func (f *fakeStore) UserByEmail(_ context.Context, email string) (store.User, error) {
	u, ok := f.users[strings.ToLower(email)]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func (f *fakeStore) StartUserSession(_ context.Context, userID string, tokenHash []byte, _ time.Time, _ string) error {
	for email, u := range f.users {
		if u.ID == userID {
			f.sessions[string(tokenHash)] = email
			f.logins++
			return nil
		}
	}
	return errors.New("no such user")
}

func (f *fakeStore) SessionUser(_ context.Context, tokenHash []byte, _ time.Time) (store.User, error) {
	email, ok := f.sessions[string(tokenHash)]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return f.users[email], nil
}

func newServer() (*Server, *fakeStore) {
	st := &fakeStore{
		users: map[string]store.User{"admin@example.com": {
			ID: "u1", OrganizationID: "o1", Email: "admin@example.com", Role: "owner",
			PasswordHash: auth.HashPassword("correct horse battery"),
		}},
		sessions: map[string]string{},
	}
	return New(st), st
}

func login(s *Server, email, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/login", strings.NewReader(string(body))))
	return w
}

func me(s *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestHealthz(t *testing.T) {
	s, st := newServer()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthz: %d, want 200", w.Code)
	}
	st.pingErr = errors.New("connection refused")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("healthz without database: %d, want 503", w.Code)
	}
}

func TestLogin(t *testing.T) {
	s, st := newServer()
	w := login(s, "Admin@Example.com", "correct horse battery")
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login set %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != sessionCookie || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 7*24*3600 {
		t.Fatalf("cookie %+v, want HttpOnly, Secure, SameSite=Lax, Path=/ and 7 days", c)
	}
	if st.logins != 1 {
		t.Fatalf("%d sessions recorded, want 1", st.logins)
	}
	w = me(s, &http.Cookie{Name: c.Name, Value: c.Value})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"email":"admin@example.com"`) {
		t.Fatalf("me with the cookie: %d %s", w.Code, w.Body)
	}
}

func TestLoginRefused(t *testing.T) {
	s, st := newServer()
	for _, c := range []struct{ email, password string }{
		{"admin@example.com", "wrong password"},
		{"nobody@example.com", "correct horse battery"},
	} {
		w := login(s, c.email, c.password)
		if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s / %s: %d with %d cookies, want 401 and none", c.email, c.password, w.Code, len(w.Result().Cookies()))
		}
	}
	if st.logins != 0 {
		t.Fatalf("%d sessions recorded, want 0", st.logins)
	}
}

func TestMeNotLoggedIn(t *testing.T) {
	s, _ := newServer()
	for _, cookie := range []*http.Cookie{nil, {Name: sessionCookie, Value: "made-up"}} {
		if w := me(s, cookie); w.Code != http.StatusUnauthorized {
			t.Errorf("me with cookie %v: %d, want 401", cookie, w.Code)
		}
	}
}

func TestLoginRateLimit(t *testing.T) {
	s, _ := newServer()
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	for i := range maxFailures {
		if w := login(s, "admin@example.com", "wrong password"); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d, want 401", i+1, w.Code)
		}
	}
	// The next attempt within the minute is refused, even with the right password.
	if w := login(s, "admin@example.com", "correct horse battery"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("right password after %d failures: %d, want 429", maxFailures, w.Code)
	}
	now = now.Add(failureWindow)
	if w := login(s, "admin@example.com", "correct horse battery"); w.Code != http.StatusOK {
		t.Fatalf("right password a minute later: %d, want 200", w.Code)
	}
	if n := len(s.failures); n != 0 {
		t.Fatalf("%d IPs with failures after a successful login, want 0", n)
	}
}
