package portal

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"netaccess/gateway/internal/session"
)

type fakeSessions struct {
	code     string // the only valid code
	loggedIn map[netip.Addr]bool
}

func (f *fakeSessions) Login(code string, ip netip.Addr, mac net.HardwareAddr) error {
	if code != f.code {
		return session.ErrInvalidTicket
	}
	f.loggedIn[ip] = true
	return nil
}

func (f *fakeSessions) Status(ip netip.Addr) (session.Status, bool) {
	return session.Status{ExpiresAt: time.Now().Add(time.Hour)}, f.loggedIn[ip]
}

func newServer() *Server {
	sessions := &fakeSessions{code: "ABCD2345", loggedIn: map[netip.Addr]bool{}}
	lookupMAC := func(netip.Addr) (net.HardwareAddr, error) { return net.ParseMAC("02:00:00:00:00:0a") }
	return New(netip.MustParseAddr("10.10.0.1"), sessions, lookupMAC)
}

func do(s *Server, method, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "10.10.0.100:40000"
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestProbesRedirectToPortal(t *testing.T) {
	s := newServer()
	for _, probe := range []string{
		"http://connectivitycheck.gstatic.com/generate_204", // Android
		"http://captive.apple.com/hotspot-detect.html",      // iOS, macOS
		"http://www.msftconnecttest.com/connecttest.txt",    // Windows
	} {
		w := do(s, http.MethodGet, probe, "")
		if w.Code != http.StatusFound || w.Header().Get("Location") != "http://10.10.0.1/" {
			t.Errorf("%s: %d %q, want 302 to http://10.10.0.1/", probe, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestLogin(t *testing.T) {
	s := newServer()
	w := do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"WRONG234"}}.Encode())
	if !strings.Contains(w.Body.String(), "Kòd sa a pa bon.") {
		t.Fatalf("wrong code: page does not show the error:\n%s", w.Body)
	}
	w = do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: status %d, want 303", w.Code)
	}
	w = do(s, http.MethodGet, "http://10.10.0.1/", "")
	if !strings.Contains(w.Body.String(), "Ou konekte") || !strings.Contains(w.Body.String(), "60 minit") {
		t.Fatalf("status page after login:\n%s", w.Body)
	}
}
