package portal

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"netaccess/gateway/internal/session"
)

type fakeSessions struct {
	code     string // the only valid code
	revoked  bool   // the gateway was revoked
	err      error  // the ticket's refusal
	loggedIn map[netip.Addr]bool
}

func (f *fakeSessions) Login(code string, ip netip.Addr, mac net.HardwareAddr) error {
	if f.revoked {
		return session.ErrGatewayRevoked
	}
	if f.err != nil {
		return f.err
	}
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

func TestLoginRevokedGateway(t *testing.T) {
	sessions := &fakeSessions{code: "ABCD2345", revoked: true, loggedIn: map[netip.Addr]bool{}}
	lookupMAC := func(netip.Addr) (net.HardwareAddr, error) { return net.ParseMAC("02:00:00:00:00:0a") }
	s := New(netip.MustParseAddr("10.10.0.1"), sessions, lookupMAC)
	w := do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
	if !strings.Contains(w.Body.String(), "Gateway sa a pa aktive.") {
		t.Fatalf("login on a revoked gateway: page does not say so:\n%s", w.Body)
	}
	if n := len(s.failures[netip.MustParseAddr("10.10.0.100")]); n != 1 {
		t.Fatalf("%d failures counted, want 1", n)
	}
}

func TestLoginRefusedTicket(t *testing.T) {
	for err, want := range map[error]string{
		session.ErrTicketRevoked:  "Tikè sa a anile.",
		session.ErrTicketNotValid: "Tikè sa a pa valid ankò.",
	} {
		s := newServer()
		s.sessions.(*fakeSessions).err = err
		w := do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%v: page does not say %q:\n%s", err, want, w.Body)
		}
		if n := len(s.failures[netip.MustParseAddr("10.10.0.100")]); n != 1 {
			t.Errorf("%v: %d failures counted, want 1", err, n)
		}
	}
}

func TestLoginRateLimit(t *testing.T) {
	s := newServer()
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	login := func(code string) *httptest.ResponseRecorder {
		return do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {code}}.Encode())
	}
	for i := range 5 {
		if w := login("WRONG234"); !strings.Contains(w.Body.String(), "Kòd sa a pa bon.") {
			t.Fatalf("wrong code %d: page does not show the error:\n%s", i+1, w.Body)
		}
	}
	// The 6th attempt within the minute is refused, even with the right code.
	for _, code := range []string{"WRONG234", "ABCD2345"} {
		if w := login(code); !strings.Contains(w.Body.String(), "Twòp kòd") {
			t.Fatalf("attempt with %s after 5 failures was not blocked:\n%s", code, w.Body)
		}
	}
	now = now.Add(time.Minute)
	if w := login("ABCD2345"); w.Code != http.StatusSeeOther {
		t.Fatalf("right code a minute later: status %d, want 303", w.Code)
	}
	if n := len(s.failures[netip.MustParseAddr("10.10.0.100")]); n != 0 {
		t.Fatalf("%d attempts counted after a successful login, want 0", n)
	}
}

// slowSessions counts the logins that reach it, and answers slowly so that
// parallel requests overlap.
type slowSessions struct {
	fakeSessions
	calls atomic.Int32
}

func (s *slowSessions) Login(code string, ip netip.Addr, mac net.HardwareAddr) error {
	s.calls.Add(1)
	time.Sleep(10 * time.Millisecond)
	return s.fakeSessions.Login(code, ip, mac)
}

func TestLoginRateLimitParallel(t *testing.T) {
	sessions := &slowSessions{fakeSessions: fakeSessions{code: "ABCD2345", loggedIn: map[netip.Addr]bool{}}}
	lookupMAC := func(netip.Addr) (net.HardwareAddr, error) { return net.ParseMAC("02:00:00:00:00:0a") }
	s := New(netip.MustParseAddr("10.10.0.1"), sessions, lookupMAC)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"WRONG234"}}.Encode())
		})
	}
	wg.Wait()
	if n := sessions.calls.Load(); n > maxFailures {
		t.Fatalf("%d of 50 parallel wrong codes were checked, want at most %d", n, maxFailures)
	}
}
