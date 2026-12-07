package api

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"netaccess/controller/internal/store"
)

// The fake store's part for the dashboard. It has a single site, siteID.

func (f *fakeStore) EndUserSession(_ context.Context, tokenHash []byte) error {
	delete(f.sessions, string(tokenHash))
	return nil
}

func (f *fakeStore) Sites(ctx context.Context, org string) ([]store.SiteInfo, error) {
	site, _ := f.Site(ctx, org, siteID)
	return []store.SiteInfo{site}, nil
}

func (f *fakeStore) Site(_ context.Context, _, id string) (store.SiteInfo, error) {
	if id != siteID {
		return store.SiteInfo{}, store.ErrNotFound
	}
	site := store.SiteInfo{ID: siteID, Name: "WiFi Delmas 33", Timezone: "America/Port-au-Prince"}
	for _, g := range f.gateways {
		switch g.Status {
		case "active":
			site.Active = append(site.Active, g.ID)
		case "pending":
			site.Pending++
		}
	}
	slices.Sort(site.Active)
	return site, nil
}

func (f *fakeStore) SiteGateways(_ context.Context, _, site string) ([]store.Gateway, error) {
	var gateways []store.Gateway
	for _, g := range f.gateways {
		if g.SiteID == site {
			gateways = append(gateways, g.Gateway)
		}
	}
	slices.SortFunc(gateways, func(a, b store.Gateway) int { return strings.Compare(a.ID, b.ID) })
	return gateways, nil
}

func (f *fakeStore) SiteBatches(_ context.Context, _, site string, limit int) ([]store.BatchInfo, error) {
	var batches []store.BatchInfo
	for id, planID := range f.batches {
		b := store.BatchInfo{ID: id, PlanName: f.plans[planID].Name, CreatedBy: "admin@example.com"}
		if at, ok := f.printed[id]; ok {
			b.PrintedAt = &at
		}
		for _, t := range f.tickets {
			if t.BatchID == id {
				b.Count++
				b.PriceHTG, b.ValidUntil = t.PriceHTG, t.ValidUntil
			}
		}
		batches = append(batches, b)
	}
	return batches, nil
}

func (f *fakeStore) PrintBatchOf(_ context.Context, _ store.User, id string, now time.Time) (store.PrintBatch, error) {
	planID, ok := f.batches[id]
	if !ok {
		return store.PrintBatch{}, store.ErrNotFound
	}
	if _, ok := f.printed[id]; !ok {
		f.printed[id] = now
	}
	b := store.PrintBatch{ID: id, SiteID: siteID, SiteName: "WiFi Delmas 33", Timezone: "America/Port-au-Prince",
		PlanName: f.plans[planID].Name, PrintedAt: f.printed[id]}
	for _, t := range f.tickets {
		if t.BatchID == id {
			b.Tickets = append(b.Tickets, store.PrintTicket{Code: t.Code, PriceHTG: t.PriceHTG, ValidUntil: t.ValidUntil, Revoked: t.RevokedAt != nil})
		}
	}
	slices.SortFunc(b.Tickets, func(a, b store.PrintTicket) int { return strings.Compare(a.Code, b.Code) })
	b.Count = len(b.Tickets)
	f.audit = append(f.audit, "ticket_batch.print")
	return b, nil
}

// browser sends dashboard requests with the cookies it got, like a browser.
type browser struct {
	t       *testing.T
	s       *Server
	cookies map[string]string
}

func newBrowser(t *testing.T, s *Server) *browser {
	return &browser{t: t, s: s, cookies: map[string]string{}}
}

func (b *browser) do(r *http.Request) *httptest.ResponseRecorder {
	for name, value := range b.cookies {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	w := httptest.NewRecorder()
	b.s.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return w
}

func (b *browser) get(path string) *httptest.ResponseRecorder {
	return b.do(httptest.NewRequest(http.MethodGet, path, nil))
}

// post sends a form, with the CSRF token of the session unless form has one.
func (b *browser) post(path string, form url.Values) *httptest.ResponseRecorder {
	if !form.Has("csrf") {
		form.Set("csrf", csrfToken(b.cookies[sessionCookie]))
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(r)
}

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// csrfOf returns the CSRF token of the first form of a page.
func csrfOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	m := csrfField.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatalf("no CSRF token in the page: %s", w.Body)
	}
	return m[1]
}

func (b *browser) login(email, password string) *httptest.ResponseRecorder {
	b.t.Helper()
	token := csrfOf(b.t, b.get("/login"))
	return b.post("/login", url.Values{"csrf": {token}, "email": {email}, "password": {password}})
}

func loggedIn(t *testing.T, s *Server, email, password string) *browser {
	t.Helper()
	b := newBrowser(t, s)
	if w := b.login(email, password); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sites" {
		t.Fatalf("login %s: %d %s", email, w.Code, w.Body)
	}
	return b
}

func wantPage(t *testing.T, w *httptest.ResponseRecorder, status int, texts ...string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
	}
	for _, text := range texts {
		if !strings.Contains(w.Body.String(), text) {
			t.Fatalf("the page lacks %q: %s", text, w.Body)
		}
	}
}

func TestDashboardLogin(t *testing.T) {
	s, st := newServer()
	b := newBrowser(t, s)
	w := b.get("/login")
	wantPage(t, w, http.StatusOK, `<form class="panel" method="post" action="/login">`)
	if b.cookies[loginCSRFCookie] == "" || csrfOf(t, w) != b.cookies[loginCSRFCookie] {
		t.Fatalf("the login form's token %q is not the login cookie's %q", csrfOf(t, w), b.cookies[loginCSRFCookie])
	}

	// Without the token, or with another one, the right password is refused.
	for _, token := range []string{"", "made-up"} {
		w = b.post("/login", url.Values{"csrf": {token}, "email": {"admin@example.com"}, "password": {"correct horse battery"}})
		wantPage(t, w, http.StatusForbidden, "Paj la te ekspire.")
		if b.cookies[sessionCookie] != "" || st.logins != 0 {
			t.Fatalf("a login without its CSRF token started a session")
		}
	}

	w = b.login("admin@example.com", "wrong password")
	wantPage(t, w, http.StatusUnauthorized, "Imèl la oswa modpas la pa bon.", `value="admin@example.com"`)

	w = b.login("Admin@Example.com", "correct horse battery")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sites" || b.cookies[sessionCookie] == "" {
		t.Fatalf("login: %d to %q, session cookie %q", w.Code, w.Header().Get("Location"), b.cookies[sessionCookie])
	}
	// The API takes the dashboard's session.
	if w := me(s, &http.Cookie{Name: sessionCookie, Value: b.cookies[sessionCookie]}); w.Code != http.StatusOK {
		t.Fatalf("/v1/me after the dashboard login: %d", w.Code)
	}
	// A logged-in user goes from the login page to the sites.
	if w := b.get("/login"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sites" {
		t.Fatalf("login page when logged in: %d to %q", w.Code, w.Header().Get("Location"))
	}
}

func TestDashboardNotLoggedIn(t *testing.T) {
	s, _ := newServer()
	b := newBrowser(t, s)
	for _, path := range []string{"/", "/sites", "/sites/" + siteID, "/plans", "/tickets"} {
		if w := b.get(path); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Errorf("%s: %d to %q, want 303 to /login", path, w.Code, w.Header().Get("Location"))
		}
	}
	// htmx, which reloads the gateways, is told to go to the login page.
	r := httptest.NewRequest(http.MethodGet, "/sites/"+siteID+"/gateways", nil)
	r.Header.Set("HX-Request", "true")
	if w := b.do(r); w.Code != http.StatusUnauthorized || w.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("htmx request: %d, HX-Redirect %q", w.Code, w.Header().Get("HX-Redirect"))
	}
}

func TestDashboardCSRF(t *testing.T) {
	s, st := newServer()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	page := b.get("/sites")
	wantPage(t, page, http.StatusOK, "Nouvo sit")
	if csrfOf(t, page) != csrfToken(b.cookies[sessionCookie]) {
		t.Fatalf("the page's token is not the session's")
	}
	other := loggedIn(t, s, "admin@example.com", "correct horse battery")
	for _, token := range []string{"", "made-up", csrfToken(other.cookies[sessionCookie])} {
		w := b.post("/sites", url.Values{"csrf": {token}, "name": {"WiFi Pétion-Ville"}})
		wantPage(t, w, http.StatusForbidden, "jeton sekirite")
	}
	if slices.Contains(st.audit, "site.create") {
		t.Fatalf("a form without the session's token created a site")
	}
	if w := b.post("/sites", url.Values{"name": {"WiFi Pétion-Ville"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sites/"+siteID {
		t.Fatalf("create site with the token: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := b.post("/sites", url.Values{"name": {"  "}}); w.Code != http.StatusBadRequest {
		t.Fatalf("create site without a name: %d", w.Code)
	}
}

func TestDashboardSecurityHeaders(t *testing.T) {
	s, _ := newServer()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	w := b.get("/sites")
	if h := w.Header(); h.Get("Content-Security-Policy") != csp || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", h)
	}
}

func TestDashboardRoles(t *testing.T) {
	s, st, h := newServerHub()
	owner := loggedIn(t, s, "admin@example.com", "correct horse battery")
	plan := createPlanForm(t, owner, "1 è", "50")
	seller := loggedIn(t, s, "seller@example.com", "seller password")

	w := seller.get("/sites/" + siteID)
	wantPage(t, w, http.StatusOK, "Kreye epi enprime")
	if strings.Contains(w.Body.String(), "Ajoute yon gateway") {
		t.Fatalf("a seller is offered to add a gateway")
	}
	for path, form := range map[string]url.Values{
		"/sites":                         {"name": {"WiFi"}},
		"/sites/" + siteID + "/gateways": {"name": {"Gateway 2"}},
		"/plans":                         {"name": {"2 è"}, "time_mode": {"continuous"}, "duration": {"2"}, "unit": {"h"}, "price_htg": {"75"}},
		"/plans/" + plan:                 {"name": {"1 è"}, "time_mode": {"continuous"}, "duration": {"1"}, "unit": {"h"}, "price_htg": {"0"}},
		"/tickets/ABCDEFGH/revoke":       {},
	} {
		wantPage(t, seller.post(path, form), http.StatusForbidden, "Wòl ou pa pèmèt ou fè sa.")
	}
	if w := seller.get("/plans/" + plan); w.Code != http.StatusForbidden {
		t.Fatalf("a seller opened the plan editor: %d", w.Code)
	}
	if n := len(st.audit); st.audit[n-1] != "plan.create" {
		t.Fatalf("a seller changed something: %v", st.audit)
	}

	// A seller sells: creates and prints a batch.
	w = seller.post("/sites/"+siteID+"/batches", url.Values{"plan_id": {plan}, "count": {"4"}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/batches/") {
		t.Fatalf("a seller creates a batch: %d %s", w.Code, w.Body)
	}
	if !slices.Contains(h.changed, siteID) {
		t.Fatalf("the site's gateways were not told of the batch")
	}
	wantPage(t, seller.get(w.Header().Get("Location")), http.StatusOK, "4 tikè 1 è")
}

// createPlanForm creates a plan of an hour with the plan form, and returns its ID.
func createPlanForm(t *testing.T, b *browser, name, price string) string {
	t.Helper()
	w := b.post("/plans", url.Values{"name": {name}, "time_mode": {"continuous"}, "duration": {"1"}, "unit": {"h"},
		"price_htg": {price}, "data_mb": {""}, "down_kbps": {"2000"}, "up_kbps": {"500"}, "idle_pause_minutes": {"5"}, "idle_threshold_kb_per_min": {"20"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create plan %s: %d %s", name, w.Code, w.Body)
	}
	for id, p := range b.s.store.(*fakeStore).plans {
		if p.Name == name {
			return id
		}
	}
	t.Fatalf("plan %s not created", name)
	return ""
}

func TestDashboardPlans(t *testing.T) {
	s, st := newServer()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	id := createPlanForm(t, b, "1 è", "50")
	p := st.plans[id]
	if p.Minutes != 60 || p.TimeMode != "continuous" || p.PriceHTG != 50 || p.DataMB != 0 || p.DownKbps != 2000 || p.UpKbps != 500 {
		t.Fatalf("plan %+v", p)
	}
	wantPage(t, b.get("/plans"), http.StatusOK, "1 è, 50 HTG", "1 è kontini", "2 Mbps desann, 500 kbps monte", `href="/plans/`+id+`"`)

	// The editor shows the duration in its largest unit.
	w := b.get("/plans/" + id)
	wantPage(t, w, http.StatusOK, `name="duration" type="number" min="1" inputmode="numeric" required value="1"`, `<option value="h" selected>`)

	w = b.post("/plans/"+id, url.Values{"name": {"1 jou"}, "time_mode": {"usage"}, "duration": {"0"}, "unit": {"d"}, "price_htg": {"200"}})
	wantPage(t, w, http.StatusBadRequest, "Dire a dwe ant 1 minit ak 366 jou.", `value="1 jou"`)
	w = b.post("/plans/"+id, url.Values{"name": {"1 jou"}, "time_mode": {"usage"}, "duration": {"1"}, "unit": {"d"}, "price_htg": {"-5"}})
	wantPage(t, w, http.StatusBadRequest, "Pri a dwe yon nonm, 0 oswa plis.")
	w = b.post("/plans/"+id, url.Values{"name": {"1 jou"}, "time_mode": {"usage"}, "duration": {"1"}, "unit": {"d"}, "price_htg": {"200"},
		"idle_pause_minutes": {"0"}, "idle_threshold_kb_per_min": {"10"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("update plan: %d %s", w.Code, w.Body)
	}
	p = st.plans[id]
	if p.ID != id || p.Name != "1 jou" || p.Minutes != 1440 || p.TimeMode != "usage" || p.PriceHTG != 200 || p.IdlePauseMinutes != 0 || p.IdleThresholdKBPerMin != 10 {
		t.Fatalf("updated plan %+v", p)
	}
	if w := b.get("/plans/00000000-0000-7000-8000-999999999999"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown plan: %d", w.Code)
	}
}

func TestPlanFormOf(t *testing.T) {
	for minutes, want := range map[int][2]string{30: {"30", "min"}, 90: {"90", "min"}, 120: {"2", "h"}, 2880: {"2", "d"}} {
		f := planFormOf(store.Plan{Minutes: minutes})
		if f.Duration != want[0] || f.Unit != want[1] {
			t.Errorf("%d minutes: %s %s, want %s %s", minutes, f.Duration, f.Unit, want[0], want[1])
		}
	}
}

func TestDashboardGateways(t *testing.T) {
	s, st, h := newServerHub()
	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")

	w := b.post("/sites/"+siteID+"/gateways", url.Values{"name": {"Gateway lakou"}})
	code := regexp.MustCompile(`-code ([2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4})`).FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusCreated || code == nil {
		t.Fatalf("add gateway: %d %s", w.Code, w.Body)
	}
	// The command is the API's, with the pin; 18:00 UTC is 13:00 in Haiti.
	wantPage(t, w, http.StatusCreated, "sudo netaccess-gateway adopt -controller https://192.168.1.10 -code "+code[1]+" -pin "+pin,
		`<dd class="pin">`+pin+`</dd>`, "jiska 8 desanm 2026 13:00")

	wantPage(t, b.get("/sites/"+siteID+"/gateways"), http.StatusOK, "Gateway lakou", "Ap tann adopsyon")
	now = now.Add(adoptionTTL)
	wantPage(t, b.get("/sites/"+siteID+"/gateways"), http.StatusOK, "Kòd adopsyon an ekspire")

	var id string
	for gid := range st.gateways {
		id = gid
	}
	seen := now.Add(-25 * time.Second)
	skew := int64(-90_000)
	g := st.gateways[id]
	g.Status, g.LastSeenAt, g.ClockSkewMS, g.Version = "active", &seen, &skew, "0.4.0"
	w = b.get("/sites/" + siteID + "/gateways")
	wantPage(t, w, http.StatusOK, "Pa an liy", "25 s de sa", "1 min an reta", `class="warn"`, "Tcheke NTP", "0.4.0")
	if strings.Contains(w.Body.String(), "<html") {
		t.Fatalf("the fragment is a whole page")
	}
	h.online[id] = true
	skew = 300
	w = b.get("/sites/" + siteID)
	wantPage(t, w, http.StatusOK, "An liy", "mwens pase 1 s", `hx-get="/sites/`+siteID+`/gateways" hx-trigger="every 30s"`)
	if strings.Contains(w.Body.String(), "Tcheke NTP") {
		t.Fatalf("a clock within a second gets a warning")
	}
	wantPage(t, b.get("/sites"), http.StatusOK, "1 sou 1 gateway an liy")

	if w := b.get("/sites/00000000-0000-7000-8000-999999999999"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown site: %d", w.Code)
	}
}

func TestFormatSkew(t *testing.T) {
	for ms, want := range map[int64]string{
		0: "mwens pase 1 s", -999: "mwens pase 1 s", 5_000: "5 s an avans", -60_000: "1 min an reta",
		-61_000: "1 min an reta!", 7_200_000: "2 è an avans!", -365 * 24 * 3600 * 1000: "365 jou an reta!",
	} {
		got, alert := formatSkew(ms)
		if alert {
			got += "!"
		}
		if got != want {
			t.Errorf("%d ms: %q, want %q", ms, got, want)
		}
	}
}

func TestDashboardBatchAndPrint(t *testing.T) {
	s, st := newServer()
	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	plan := createPlanForm(t, b, "1 è", "50")

	for _, form := range []url.Values{
		{"plan_id": {plan}, "count": {"0"}},
		{"plan_id": {plan}, "count": {"10001"}},
		{"plan_id": {plan}, "count": {"10"}, "valid_until": {"2026-12-06"}},
		{"plan_id": {"00000000-0000-7000-8000-999999999999"}, "count": {"10"}},
	} {
		if w := b.post("/sites/"+siteID+"/batches", form); w.Code != http.StatusBadRequest {
			t.Errorf("batch %v: %d, want 400", form, w.Code)
		}
	}
	if len(st.tickets) != 0 {
		t.Fatalf("%d tickets created by refused batches", len(st.tickets))
	}

	// Valid through the 31st in Haiti: until 04:59:59 UTC on January 1st.
	w := b.post("/sites/"+siteID+"/batches", url.Values{"plan_id": {plan}, "count": {"3"}, "valid_until": {"2026-12-31"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create batch: %d %s", w.Code, w.Body)
	}
	for _, tk := range st.tickets {
		if want := time.Date(2027, 1, 1, 4, 59, 59, 0, time.UTC); !tk.ValidUntil.Equal(want) {
			t.Fatalf("valid_until %v, want %v", tk.ValidUntil, want)
		}
	}
	print := w.Header().Get("Location")
	w = b.get(print)
	wantPage(t, w, http.StatusOK, "3 tikè 1 è", "WiFi Delmas 33", "50 HTG", "Valid jiska 31 desanm 2026 23:59", "data-print")
	for code := range st.tickets {
		wantPage(t, w, http.StatusOK, `<div class="t-code">`+code[:4]+"-"+code[4:]+"</div>")
	}
	if !slices.Contains(st.audit, "ticket_batch.print") {
		t.Fatalf("the print is not in the audit log: %v", st.audit)
	}
	wantPage(t, b.get("/sites/"+siteID), http.StatusOK, "3 tikè 1 è, 50 HTG", "Enprime ankò")

	// The default validity is 90 days.
	b.post("/sites/"+siteID+"/batches", url.Values{"plan_id": {plan}, "count": {"1"}})
	n := 0
	for _, tk := range st.tickets {
		if tk.ValidUntil.Equal(now.Add(defaultValidity)) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d tickets valid 90 days, want 1", n)
	}
	if w := b.get("/batches/00000000-0000-7000-8000-999999999999/print"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown batch: %d", w.Code)
	}
}

func TestDashboardRevokeTicket(t *testing.T) {
	s, st, h := newServerHub()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	plan := createPlanForm(t, b, "1 è", "50")
	b.post("/sites/"+siteID+"/batches", url.Values{"plan_id": {plan}, "count": {"1"}})
	var code string
	for c := range st.tickets {
		code = c
	}
	shown := strings.ToLower(code[:4] + "-" + code[4:])
	w := b.get("/tickets?code=" + shown)
	wantPage(t, w, http.StatusOK, "Poko itilize", "WiFi Delmas 33", `action="/tickets/`+code+`/revoke"`, "hx-confirm")
	h.changed = nil
	w = b.post("/tickets/"+code+"/revoke", url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/tickets?code="+code {
		t.Fatalf("revoke: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if st.tickets[code].RevokedAt == nil || !slices.Equal(h.changed, []string{siteID}) {
		t.Fatalf("the ticket is not revoked, or its gateways were not told (%v)", h.changed)
	}
	w = b.get("/tickets?code=" + code)
	wantPage(t, w, http.StatusOK, `<span class="st st-revoked">Anile</span>`)
	if strings.Contains(w.Body.String(), "/revoke") {
		t.Fatalf("a revoked ticket can be revoked again")
	}
	// Revoking it again, from an old page, says it is revoked.
	if w := b.post("/tickets/"+code+"/revoke", url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke again: %d", w.Code)
	}
	wantPage(t, b.get("/tickets?code=NOPE2345"), http.StatusNotFound, "Pa gen tikè ak kòd NOPE2345.")
}

func TestDashboardLogout(t *testing.T) {
	s, st := newServer()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	session := b.cookies[sessionCookie]
	if w := b.post("/logout", url.Values{"csrf": {""}}); w.Code != http.StatusForbidden {
		t.Fatalf("logout without the CSRF token: %d", w.Code)
	}
	w := b.post("/logout", url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || b.cookies[sessionCookie] != "" {
		t.Fatalf("logout: %d to %q, cookie %q", w.Code, w.Header().Get("Location"), b.cookies[sessionCookie])
	}
	if len(st.sessions) != 0 {
		t.Fatalf("the session is still stored")
	}
	if w := me(s, &http.Cookie{Name: sessionCookie, Value: session}); w.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/me with the old cookie: %d, want 401", w.Code)
	}
}

func TestAPILogout(t *testing.T) {
	s, st := newServer()
	cookie := loginCookie(t, s, "admin@example.com", "correct horse battery")
	w := call(s, "POST", "/v1/logout", "", cookie)
	if w.Code != http.StatusNoContent || len(st.sessions) != 0 {
		t.Fatalf("logout: %d, %d sessions left", w.Code, len(st.sessions))
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Name != sessionCookie || c[0].MaxAge >= 0 {
		t.Fatalf("logout cookies %v, want the session cookie cleared", c)
	}
	if w := me(s, cookie); w.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/me after logout: %d", w.Code)
	}
}

func TestStatic(t *testing.T) {
	s, _ := newServer()
	r := httptest.NewRequest(http.MethodGet, staticURL("htmx.min.js"), nil)
	r.Header.Set("Accept-Encoding", "gzip, deflate, br")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" ||
		!strings.Contains(w.Header().Get("Cache-Control"), "immutable") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("htmx: %d %v", w.Code, w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !strings.HasPrefix(string(body), "var htmx=") {
		t.Fatalf("htmx starts with %q", body[:20])
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/style.css", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Body.String(), "@page { size: A4") {
		t.Fatalf("style.css without gzip: %d %v", w.Code, w.Header())
	}
	if w := call(s, "GET", "/static/nothing.js", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown file: %d", w.Code)
	}
}

func TestDashboardGzip(t *testing.T) {
	s, _ := newServer()
	b := loggedIn(t, s, "admin@example.com", "correct horse battery")
	r := httptest.NewRequest(http.MethodGet, "/plans", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	w := b.do(r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("plans: %d %v", w.Code, w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(zr); !strings.Contains(string(body), "Nouvo plan") {
		t.Fatalf("gzipped page: %s", body)
	}
}
