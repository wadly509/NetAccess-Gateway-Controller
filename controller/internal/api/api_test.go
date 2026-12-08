package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

type fakeStore struct {
	pingErr  error
	users    map[string]store.User // by email
	sessions map[string]string     // token hash -> email
	logins   int
	gateways map[string]*fakeGateway  // by ID
	plans    map[string]store.Plan    // by ID
	tickets  map[string]*store.Ticket // by code
	// Sessions of each ticket, by code.
	ticketSessions map[string][]store.Session
	batches        map[string]string    // plan ID, by batch ID
	printed        map[string]time.Time // first print, by batch ID
	audit          []string             // actions
	site           store.Site
}

type fakeGateway struct {
	store.Gateway
	codeHash, tokenHash string
	expires             time.Time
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

func (f *fakeStore) CreateSite(_ context.Context, user store.User, name string) (store.Site, error) {
	f.audit = append(f.audit, "site.create")
	return store.Site{ID: siteID, Name: name}, nil
}

func (f *fakeStore) UpdateSite(_ context.Context, _ store.User, id string, change func(*store.Site) error) (store.Site, error) {
	if id != siteID {
		return store.Site{}, store.ErrNotFound
	}
	site := f.site
	if err := change(&site); err != nil {
		return store.Site{}, err
	}
	site.ConfigRev++
	f.site = site
	f.audit = append(f.audit, "site.update")
	return site, nil
}

func (f *fakeStore) AddGateway(_ context.Context, user store.User, site, name string, codeHash []byte, expires time.Time) (store.Gateway, error) {
	if site != siteID {
		return store.Gateway{}, store.ErrNotFound
	}
	id := fmt.Sprintf("00000000-0000-7000-8000-%012d", len(f.gateways)+1)
	g := &fakeGateway{Gateway: store.Gateway{ID: id, SiteID: site, Name: name, Status: "pending", AdoptionExpiresAt: &expires},
		codeHash: string(codeHash), expires: expires}
	f.gateways[id] = g
	f.audit = append(f.audit, "gateway.add")
	return g.Gateway, nil
}

func (f *fakeStore) Gateway(_ context.Context, _, id string) (store.Gateway, error) {
	g, ok := f.gateways[id]
	if !ok {
		return store.Gateway{}, store.ErrNotFound
	}
	return g.Gateway, nil
}

func (f *fakeStore) RevokeGateway(_ context.Context, _ store.User, id string, now time.Time) (store.Gateway, error) {
	g, ok := f.gateways[id]
	if !ok {
		return store.Gateway{}, store.ErrNotFound
	}
	if g.Status == "revoked" {
		return store.Gateway{}, store.ErrRevoked
	}
	g.Status, g.RevokedAt, g.tokenHash, g.codeHash = "revoked", &now, "", ""
	f.audit = append(f.audit, "gateway.revoke")
	return g.Gateway, nil
}

func (f *fakeStore) Adopt(_ context.Context, codeHash, tokenHash []byte, version, hostname, wanMAC string, now time.Time) (store.Adoption, error) {
	for _, g := range f.gateways {
		if g.Status == "pending" && g.codeHash == string(codeHash) && now.Before(g.expires) {
			g.Status, g.tokenHash, g.codeHash, g.Version, g.Hostname, g.WANMAC = "active", string(tokenHash), "", version, hostname, wanMAC
			return store.Adoption{GatewayID: g.ID, SiteName: "WiFi Delmas 33"}, nil
		}
	}
	return store.Adoption{}, store.ErrNotFound
}

func (f *fakeStore) CreatePlan(_ context.Context, _ store.User, p store.Plan) (store.Plan, error) {
	p.ID = fmt.Sprintf("00000000-0000-7000-8000-1%011d", len(f.plans)+1)
	f.plans[p.ID] = p
	f.audit = append(f.audit, "plan.create")
	return p, nil
}

func (f *fakeStore) Plans(context.Context, string) ([]store.Plan, error) {
	var plans []store.Plan
	for _, p := range f.plans {
		plans = append(plans, p)
	}
	return plans, nil
}

func (f *fakeStore) UpdatePlan(_ context.Context, _ store.User, id string, change func(*store.Plan) error) (store.Plan, error) {
	p, ok := f.plans[id]
	if !ok {
		return store.Plan{}, store.ErrNoPlan
	}
	if err := change(&p); err != nil {
		return store.Plan{}, err
	}
	f.plans[id] = p
	f.audit = append(f.audit, "plan.update")
	return p, nil
}

func (f *fakeStore) CreateBatch(_ context.Context, _ store.User, site, planID string, count int, validUntil time.Time) (store.Batch, error) {
	if site != siteID {
		return store.Batch{}, store.ErrNotFound
	}
	p, ok := f.plans[planID]
	if !ok {
		return store.Batch{}, store.ErrNoPlan
	}
	b := store.Batch{ID: fmt.Sprintf("00000000-0000-7000-8000-2%011d", len(f.batches)+1), SiteID: site, PlanID: planID, Count: count, PriceHTG: p.PriceHTG, ValidUntil: validUntil}
	for range count {
		code := protocol.NewCode(8)
		b.Codes = append(b.Codes, code)
		f.tickets[code] = &store.Ticket{Code: code, SiteID: site, BatchID: b.ID, TimeMode: p.TimeMode, Minutes: p.Minutes,
			PriceHTG: p.PriceHTG, ValidUntil: validUntil}
	}
	f.batches[b.ID] = planID
	f.audit = append(f.audit, "ticket_batch.create")
	return b, nil
}

func (f *fakeStore) Ticket(_ context.Context, _, code string) (store.Ticket, error) {
	t, ok := f.tickets[code]
	if !ok {
		return store.Ticket{}, store.ErrNotFound
	}
	return *t, nil
}

func (f *fakeStore) RevokeTicket(_ context.Context, _ store.User, code string, now time.Time) (store.Ticket, error) {
	t, ok := f.tickets[code]
	if !ok {
		return store.Ticket{}, store.ErrNotFound
	}
	if t.RevokedAt != nil {
		return store.Ticket{}, store.ErrTicketRevoked
	}
	t.RevokedAt = &now
	f.audit = append(f.audit, "ticket.revoke")
	return *t, nil
}

func (f *fakeStore) TicketSessions(_ context.Context, _, code string) ([]store.Session, error) {
	if _, ok := f.tickets[code]; !ok {
		return nil, store.ErrNotFound
	}
	return f.ticketSessions[code], nil
}

type fakeHub struct {
	http.Handler
	online  map[string]bool
	revoked []string
	changed []string // sites whose tickets changed
	configs []string // sites whose config changed
	plans   int      // times the plans changed
}

func (h *fakeHub) Online(id string) bool        { return h.online[id] }
func (h *fakeHub) Revoke(id string)             { h.revoked = append(h.revoked, id) }
func (h *fakeHub) TicketsChanged(siteID string) { h.changed = append(h.changed, siteID) }
func (h *fakeHub) ConfigChanged(siteID string)  { h.configs = append(h.configs, siteID) }
func (h *fakeHub) PlansChanged()                { h.plans++ }

const (
	siteID = "0193a5c2-0000-7000-8000-00000000000a"
	pin    = "M3QX-7KA2-AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH-JJJJ-KKKK-LLLL"
)

func newServer() (*Server, *fakeStore) {
	s, st, _ := newServerHub()
	return s, st
}

func newServerHub() (*Server, *fakeStore, *fakeHub) {
	st := &fakeStore{
		users: map[string]store.User{
			"admin@example.com": {
				ID: "u1", OrganizationID: "o1", Email: "admin@example.com", Role: "owner",
				PasswordHash: auth.HashPassword("correct horse battery"),
			},
			"seller@example.com": {
				ID: "u2", OrganizationID: "o1", Email: "seller@example.com", Role: "seller",
				PasswordHash: auth.HashPassword("seller password"),
			},
		},
		sessions: map[string]string{},
		gateways: map[string]*fakeGateway{},
		plans:    map[string]store.Plan{},
		tickets:  map[string]*store.Ticket{},
		batches:  map[string]string{},
		printed:  map[string]time.Time{},
		site:     store.Site{ID: siteID, Name: "WiFi Delmas 33", WalledGarden: []string{}, BlockTethering: true, ConfigRev: 1},
	}
	h := &fakeHub{Handler: http.NotFoundHandler(), online: map[string]bool{}}
	return New(st, h, Controller{URL: "https://192.168.1.10", Pin: pin}), st, h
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
	if n := len(s.logins.failures); n != 0 {
		t.Fatalf("%d IPs with failures after a successful login, want 0", n)
	}
}
