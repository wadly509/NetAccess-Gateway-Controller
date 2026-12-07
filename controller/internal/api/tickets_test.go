package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

func createPlan(t *testing.T, s *Server, cookie *http.Cookie, body string) store.Plan {
	t.Helper()
	w := call(s, "POST", "/v1/plans", body, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("create plan %s: %d %s", body, w.Code, w.Body)
	}
	var p store.Plan
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlans(t *testing.T) {
	s, st := newServer()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	seller := loginCookie(t, s, "seller@example.com", "seller password")

	p := createPlan(t, s, owner, `{"name": " 1 è ", "minutes": 60, "price_htg": 25}`)
	want := store.Plan{ID: p.ID, Name: "1 è", TimeMode: protocol.TimeModeContinuous, Minutes: 60,
		IdlePauseMinutes: 5, IdleThresholdKBPerMin: 20, PriceHTG: 25}
	if p != want {
		t.Fatalf("plan %+v, want the defaults of section 5: %+v", p, want)
	}
	for _, body := range []string{
		`{"minutes": 60}`,
		`{"name": "x", "minutes": 0}`,
		`{"name": "x", "minutes": 600000}`,
		`{"name": "x", "minutes": 60, "time_mode": "weekly"}`,
		`{"name": "x", "minutes": 60, "price_htg": -5}`,
		`{"name": "x", "minutes": 60, "price": 25}`,
	} {
		if w := call(s, "POST", "/v1/plans", body, owner); w.Code != http.StatusBadRequest {
			t.Errorf("create plan %s: %d, want 400", body, w.Code)
		}
	}
	if w := call(s, "POST", "/v1/plans", `{"name": "x", "minutes": 60}`, seller); w.Code != http.StatusForbidden {
		t.Fatalf("seller creates a plan: %d, want 403", w.Code)
	}
	w := call(s, "GET", "/v1/plans", "", seller)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"`+p.ID+`"`) {
		t.Fatalf("seller lists the plans: %d %s", w.Code, w.Body)
	}

	// PATCH changes the fields it gives, and nothing else.
	w = call(s, "PATCH", "/v1/plans/"+p.ID, `{"price_htg": 30, "time_mode": "usage"}`, owner)
	want.PriceHTG, want.TimeMode = 30, protocol.TimeModeUsage
	if w.Code != http.StatusOK || st.plans[p.ID] != want {
		t.Fatalf("patch: %d %s, plan %+v, want %+v", w.Code, w.Body, st.plans[p.ID], want)
	}
	for body, code := range map[string]int{
		`{"minutes": -1}`:      http.StatusBadRequest,
		`{"id": "other"}`:      http.StatusOK, // the id cannot change
		`{"price_htg": "ten"}`: http.StatusBadRequest,
	} {
		if w := call(s, "PATCH", "/v1/plans/"+p.ID, body, owner); w.Code != code {
			t.Errorf("patch %s: %d, want %d", body, w.Code, code)
		}
	}
	if st.plans[p.ID] != want {
		t.Fatalf("plan after refused patches: %+v, want %+v", st.plans[p.ID], want)
	}
	for path, cookie := range map[string]*http.Cookie{
		"/v1/plans/" + p.ID: seller,
		"/v1/plans/0193a5c2-0000-7000-8000-0000000000ff": owner,
		"/v1/plans/not-a-uuid":                           owner,
	} {
		if w := call(s, "PATCH", path, `{"price_htg": 1}`, cookie); w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
			t.Errorf("patch %s: %d, want 403 or 404", path, w.Code)
		}
	}
	if n := len(slices.DeleteFunc(slices.Clone(st.audit), func(a string) bool { return a != "plan.update" })); n != 2 {
		t.Fatalf("audit log %v, want 2 plan.update", st.audit)
	}
}

func TestCreateBatch(t *testing.T) {
	s, st, h := newServerHub()
	now := time.Date(2026, 12, 5, 14, 3, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	seller := loginCookie(t, s, "seller@example.com", "seller password")
	p := createPlan(t, s, owner, `{"name": "1 è", "minutes": 60, "price_htg": 25}`)

	// A seller sells tickets.
	w := call(s, "POST", "/v1/sites/"+siteID+"/ticket-batches", `{"plan_id": "`+p.ID+`", "count": 3}`, seller)
	if w.Code != http.StatusCreated {
		t.Fatalf("create batch: %d %s", w.Code, w.Body)
	}
	var b store.Batch
	json.Unmarshal(w.Body.Bytes(), &b)
	if b.Count != 3 || len(b.Codes) != 3 || b.PriceHTG != 25 || !b.ValidUntil.Equal(now.AddDate(0, 0, 90)) {
		t.Fatalf("batch %+v, want 3 codes at 25 HTG valid 90 days", b)
	}
	for _, code := range b.Codes {
		if !regexp.MustCompile(`^[2-9A-HJ-NP-Z]{8}$`).MatchString(code) {
			t.Fatalf("code %q", code)
		}
	}
	if !slices.Equal(h.changed, []string{siteID}) {
		t.Fatalf("hub told about sites %v, want %s", h.changed, siteID)
	}

	later := now.Add(time.Hour)
	w = call(s, "POST", "/v1/sites/"+siteID+"/ticket-batches", `{"plan_id": "`+p.ID+`", "count": 1, "valid_until": "`+later.Format(time.RFC3339)+`"}`, owner)
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"valid_until":"2026-12-05T15:03:00Z"`) {
		t.Fatalf("batch with valid_until: %d %s", w.Code, w.Body)
	}

	for _, c := range []struct {
		site, body string
		want       int
	}{
		{siteID, `{"plan_id": "` + p.ID + `", "count": 0}`, http.StatusBadRequest},
		{siteID, `{"plan_id": "` + p.ID + `", "count": 10001}`, http.StatusBadRequest},
		{siteID, `{"plan_id": "1 è", "count": 1}`, http.StatusBadRequest},
		{siteID, `{"plan_id": "0193a5c2-0000-7000-8000-0000000000ff", "count": 1}`, http.StatusBadRequest},
		{siteID, `{"plan_id": "` + p.ID + `", "count": 1, "valid_until": "` + now.Format(time.RFC3339) + `"}`, http.StatusBadRequest},
		{"0193a5c2-0000-7000-8000-0000000000ff", `{"plan_id": "` + p.ID + `", "count": 1}`, http.StatusNotFound},
	} {
		if w := call(s, "POST", "/v1/sites/"+c.site+"/ticket-batches", c.body, owner); w.Code != c.want {
			t.Errorf("site %s, %s: %d, want %d", c.site, c.body, w.Code, c.want)
		}
	}
	if len(h.changed) != 2 || len(st.tickets) != 4 {
		t.Fatalf("hub told %d times, %d tickets, want 2 and 4", len(h.changed), len(st.tickets))
	}
}

func TestRevokeTicket(t *testing.T) {
	s, st, h := newServerHub()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	seller := loginCookie(t, s, "seller@example.com", "seller password")
	p := createPlan(t, s, owner, `{"name": "1 è", "minutes": 60}`)
	call(s, "POST", "/v1/sites/"+siteID+"/ticket-batches", `{"plan_id": "`+p.ID+`", "count": 1}`, owner)
	var code string
	for code = range st.tickets {
	}
	typed := strings.ToLower(code[:4] + "-" + code[4:])

	if w := call(s, "GET", "/v1/tickets/"+typed, "", seller); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked_at":null`) {
		t.Fatalf("ticket: %d %s", w.Code, w.Body)
	}
	if w := call(s, "POST", "/v1/tickets/"+code+"/revoke", "", seller); w.Code != http.StatusForbidden {
		t.Fatalf("seller revokes a ticket: %d, want 403", w.Code)
	}
	h.changed = nil
	if w := call(s, "POST", "/v1/tickets/"+typed+"/revoke", "", owner); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"revoked_at":null`) {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(h.changed, []string{siteID}) || !slices.Contains(st.audit, "ticket.revoke") {
		t.Fatalf("hub told %v, audit log %v", h.changed, st.audit)
	}
	if w := call(s, "POST", "/v1/tickets/"+code+"/revoke", "", owner); w.Code != http.StatusConflict {
		t.Fatalf("revoking again: %d, want 409", w.Code)
	}
	for _, path := range []string{"/v1/tickets/WRONG234", "/v1/tickets/WRONG234/revoke"} {
		method := "GET"
		if strings.HasSuffix(path, "revoke") {
			method = "POST"
		}
		if w := call(s, method, path, "", owner); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", method, path, w.Code)
		}
	}
}

func TestTicketSessions(t *testing.T) {
	s, st, _ := newServerHub()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	seller := loginCookie(t, s, "seller@example.com", "seller password")
	p := createPlan(t, s, owner, `{"name": "1 è", "minutes": 60}`)
	call(s, "POST", "/v1/sites/"+siteID+"/ticket-batches", `{"plan_id": "`+p.ID+`", "count": 1}`, owner)
	var code string
	for code = range st.tickets {
	}
	if w := call(s, "GET", "/v1/tickets/"+code+"/sessions", "", seller); w.Code != http.StatusOK || w.Body.String() != "[]\n" {
		t.Fatalf("sessions of an unused ticket: %d %q, want []", w.Code, w.Body)
	}
	st.ticketSessions = map[string][]store.Session{code: {{ID: "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b", BytesDown: 1048576}}}
	w := call(s, "GET", "/v1/tickets/"+strings.ToLower(code)+"/sessions", "", seller)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"bytes_down":1048576`) {
		t.Fatalf("sessions: %d %s", w.Code, w.Body)
	}
	if w := call(s, "GET", "/v1/tickets/WRONG234/sessions", "", owner); w.Code != http.StatusNotFound {
		t.Fatalf("sessions of an unknown ticket: %d, want 404", w.Code)
	}
}
