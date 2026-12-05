package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// call sends a request as the user logged in with cookie, or as nobody.
func call(s *Server, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func loginCookie(t *testing.T, s *Server, email, password string) *http.Cookie {
	t.Helper()
	w := login(s, email, password)
	if w.Code != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, w.Code, w.Body)
	}
	c := w.Result().Cookies()[0]
	return &http.Cookie{Name: c.Name, Value: c.Value}
}

type addedGateway struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	AdoptionCode string `json:"adoption_code"`
	Pin          string `json:"pin"`
	AdoptCommand string `json:"adopt_command"`
}

func addGateway(t *testing.T, s *Server, cookie *http.Cookie) addedGateway {
	t.Helper()
	w := call(s, "POST", "/v1/sites/"+siteID+"/gateways", `{"name": "Gateway 1"}`, cookie)
	if w.Code != http.StatusCreated {
		t.Fatalf("add gateway: %d %s", w.Code, w.Body)
	}
	var g addedGateway
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func adopt(s *Server, code string) *httptest.ResponseRecorder {
	return call(s, "POST", "/v1/adopt", `{"code": "`+code+`", "version": "0.2.0", "wan_mac": "52:54:00:12:34:56", "hostname": "gw1"}`, nil)
}

func TestAdopt(t *testing.T) {
	s, st := newServer()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	if w := call(s, "POST", "/v1/sites", `{"name": "WiFi Delmas 33"}`, owner); w.Code != http.StatusCreated {
		t.Fatalf("create site: %d %s", w.Code, w.Body)
	}
	g := addGateway(t, s, owner)
	if g.Status != "pending" || !regexp.MustCompile(`^[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$`).MatchString(g.AdoptionCode) || g.Pin != pin {
		t.Fatalf("added gateway %+v", g)
	}
	if want := "sudo netaccess-gateway adopt -controller https://192.168.1.10 -code " + g.AdoptionCode + " -pin " + pin; g.AdoptCommand != want {
		t.Fatalf("command %q, want %q", g.AdoptCommand, want)
	}

	// The code works typed in lower case, without its dash.
	w := adopt(s, strings.ToLower(strings.ReplaceAll(g.AdoptionCode, "-", "")))
	if w.Code != http.StatusOK {
		t.Fatalf("adopt: %d %s", w.Code, w.Body)
	}
	var resp map[string]string
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["gateway_id"] != g.ID || resp["site_name"] != "WiFi Delmas 33" || resp["ws_url"] != "wss://example.com/v1/gateway/ws" || len(resp["token"]) != 43 {
		t.Fatalf("adopt answered %v", resp)
	}
	if fg := st.gateways[g.ID]; fg.Status != "active" || fg.Hostname != "gw1" || fg.WANMAC != "52:54:00:12:34:56" {
		t.Fatalf("gateway after adoption: %+v", fg.Gateway)
	}
	if w := adopt(s, g.AdoptionCode); w.Code != http.StatusForbidden {
		t.Fatalf("same code again: %d, want 403", w.Code)
	}
	if !slices.Equal(st.audit, []string{"site.create", "gateway.add"}) {
		t.Fatalf("audit log %v", st.audit)
	}
}

func TestAdoptExpired(t *testing.T) {
	s, _ := newServer()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	g := addGateway(t, s, owner)
	now := time.Now().Add(adoptionTTL)
	s.now = func() time.Time { return now }
	if w := adopt(s, g.AdoptionCode); w.Code != http.StatusForbidden {
		t.Fatalf("code after %v: %d, want 403", adoptionTTL, w.Code)
	}
}

func TestAdoptRateLimit(t *testing.T) {
	s, _ := newServer()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	g := addGateway(t, s, owner)
	for i := range maxFailures {
		if w := adopt(s, "WRONG234"); w.Code != http.StatusForbidden {
			t.Fatalf("wrong code %d: %d, want 403", i+1, w.Code)
		}
	}
	// The next attempt within the minute is refused, even with the right code.
	if w := adopt(s, g.AdoptionCode); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "60" {
		t.Fatalf("right code after %d wrong ones: %d, want 429", maxFailures, w.Code)
	}
	// Failed logins and adoptions are limited separately.
	if w := login(s, "admin@example.com", "correct horse battery"); w.Code != http.StatusOK {
		t.Fatalf("login during the adoption block: %d, want 200", w.Code)
	}
}

func TestGatewayRoles(t *testing.T) {
	s, _, h := newServerHub()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	seller := loginCookie(t, s, "seller@example.com", "seller password")
	g := addGateway(t, s, owner)
	for _, c := range []struct {
		method, path string
		cookie       *http.Cookie
		want         int
	}{
		{"POST", "/v1/sites", nil, http.StatusUnauthorized},
		{"POST", "/v1/sites", seller, http.StatusForbidden},
		{"POST", "/v1/sites/" + siteID + "/gateways", seller, http.StatusForbidden},
		{"POST", "/v1/gateways/" + g.ID + "/revoke", seller, http.StatusForbidden},
		{"GET", "/v1/gateways/" + g.ID, nil, http.StatusUnauthorized},
		{"GET", "/v1/gateways/" + g.ID, seller, http.StatusOK},
		{"GET", "/v1/gateways/not-a-uuid", owner, http.StatusNotFound},
		{"POST", "/v1/sites/0193a5c2-0000-7000-8000-0000000000ff/gateways", owner, http.StatusNotFound},
	} {
		if w := call(s, c.method, c.path, `{"name": "x"}`, c.cookie); w.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, w.Code, c.want)
		}
	}
	if len(h.revoked) != 0 {
		t.Fatalf("revoked %v", h.revoked)
	}
}

func TestRevokeGateway(t *testing.T) {
	s, st, h := newServerHub()
	owner := loginCookie(t, s, "admin@example.com", "correct horse battery")
	g := addGateway(t, s, owner)
	adopt(s, g.AdoptionCode)
	h.online[g.ID] = true
	w := call(s, "GET", "/v1/gateways/"+g.ID, "", owner)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"online":true`) {
		t.Fatalf("gateway: %d %s", w.Code, w.Body)
	}

	w = call(s, "POST", "/v1/gateways/"+g.ID+"/revoke", "", owner)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"revoked"`) {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(h.revoked, []string{g.ID}) || !slices.Contains(st.audit, "gateway.revoke") {
		t.Fatalf("hub revoked %v, audit log %v", h.revoked, st.audit)
	}
	if w := call(s, "POST", "/v1/gateways/"+g.ID+"/revoke", "", owner); w.Code != http.StatusConflict {
		t.Fatalf("revoking again: %d, want 409", w.Code)
	}
}
