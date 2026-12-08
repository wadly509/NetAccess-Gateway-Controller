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
	usage    bool   // its time mode is usage
	refusal  error  // why the ticket cannot open a session again, once paused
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
	return session.Status{Left: time.Hour, Pausable: f.usage}, f.loggedIn[ip]
}

var validUntil = time.Date(2027, 3, 5, 14, 3, 0, 0, time.UTC)

func (f *fakeSessions) Pause(ip netip.Addr) (session.Paused, error) {
	if !f.usage || !f.loggedIn[ip] {
		return session.Paused{}, session.ErrNotPausable
	}
	delete(f.loggedIn, ip)
	return session.Paused{Code: f.code, Left: 37*time.Minute - 30*time.Second, ValidUntil: validUntil, Refusal: f.refusal}, nil
}

func (f *fakeSessions) Resumable(code string) (session.Paused, bool) {
	if !f.usage || code != f.code || f.refusal != nil {
		return session.Paused{}, false
	}
	return session.Paused{Code: f.code, Left: 37*time.Minute - 30*time.Second, ValidUntil: validUntil}, true
}

func newServer() *Server {
	sessions := &fakeSessions{code: "ABCD2345", loggedIn: map[netip.Addr]bool{}}
	lookupMAC := func(netip.Addr) (net.HardwareAddr, error) { return net.ParseMAC("02:00:00:00:00:0a") }
	return New(netip.MustParseAddr("10.10.0.1"), sessions, lookupMAC)
}

// do sends a request from the portal's own page.
func do(s *Server, method, target, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	return doFrom(s, http.Header{"Origin": {"http://10.10.0.1"}}, method, target, body, cookies...)
}

func doFrom(s *Server, header http.Header, method, target, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "10.10.0.100:40000"
	for k, v := range header {
		r.Header[k] = v
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		r.AddCookie(c)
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

// In usage mode, the page has a Pause button. Pause keeps the code in a
// cookie, and the page then shows the time left and a Continue button above
// the code form (section 4.6).
func TestPause(t *testing.T) {
	s := newServer()
	s.sessions.(*fakeSessions).usage = true
	do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
	if w := do(s, http.MethodGet, "http://10.10.0.1/", ""); !strings.Contains(w.Body.String(), `action="/pause"`) {
		t.Fatalf("page in usage mode has no Pause button:\n%s", w.Body)
	}
	w := do(s, http.MethodPost, "http://10.10.0.1/pause", "")
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("Pause set cookies %v, want one", cookies)
	}
	c := cookies[0]
	if c.Name != "code" || c.Value != "ABCD2345" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || !c.Expires.Equal(validUntil) {
		t.Fatalf("cookie %+v, want the code, HttpOnly, SameSite=Lax, until valid_until", c)
	}
	page := w.Body.String()
	for _, want := range []string{"Tan ki rete: <b>37 minit</b>. Antre kòd ou ankò pou w kontinye.", `action="/continue"`, `action="/login"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page after Pause lacks %q:\n%s", want, page)
		}
	}
	// With the cookie, the page shows the same; without it, only the form.
	if w := do(s, http.MethodGet, "http://10.10.0.1/", "", c); !strings.Contains(w.Body.String(), `action="/continue"`) {
		t.Fatalf("page with the cookie has no Continue button:\n%s", w.Body)
	}
	if w := do(s, http.MethodGet, "http://10.10.0.1/", ""); strings.Contains(w.Body.String(), `action="/continue"`) {
		t.Fatalf("page without the cookie has a Continue button:\n%s", w.Body)
	}
	if w := do(s, http.MethodGet, "http://10.10.0.1/", "", &http.Cookie{Name: "code", Value: "WRONG234"}); strings.Contains(w.Body.String(), `action="/continue"`) {
		t.Fatalf("page with the cookie of another ticket has a Continue button:\n%s", w.Body)
	}

	// Continue logs in with the cookie's code.
	if w := do(s, http.MethodPost, "http://10.10.0.1/continue", "", c); w.Code != http.StatusSeeOther {
		t.Fatalf("Continue with the cookie: %d, want 303", w.Code)
	}
	if !s.sessions.(*fakeSessions).loggedIn[netip.MustParseAddr("10.10.0.100")] {
		t.Fatal("Continue did not log in")
	}
	do(s, http.MethodPost, "http://10.10.0.1/pause", "")
	if w := do(s, http.MethodPost, "http://10.10.0.1/continue", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `action="/login"`) {
		t.Fatalf("Continue without the cookie: %d, want the code form:\n%s", w.Code, w.Body)
	}
	if w := do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode()); w.Code != http.StatusSeeOther {
		t.Fatalf("login after Pause: %d, want 303", w.Code)
	}
}

// In continuous mode, there is no Pause button, and Pause does nothing.
func TestNoPauseInContinuousMode(t *testing.T) {
	s := newServer()
	do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
	if w := do(s, http.MethodGet, "http://10.10.0.1/", ""); strings.Contains(w.Body.String(), "/pause") {
		t.Fatalf("page in continuous mode has a Pause button:\n%s", w.Body)
	}
	w := do(s, http.MethodPost, "http://10.10.0.1/pause", "")
	if len(w.Result().Cookies()) != 0 || !strings.Contains(w.Body.String(), "Ou konekte") {
		t.Fatalf("Pause in continuous mode: cookies %v, page:\n%s", w.Result().Cookies(), w.Body)
	}
}

// Past its valid_until, a paused ticket cannot open a session again: the
// page says so, with neither a cookie nor a Continue button.
func TestPausePastValidUntil(t *testing.T) {
	s := newServer()
	f := s.sessions.(*fakeSessions)
	f.usage, f.refusal = true, session.ErrTicketNotValid
	do(s, http.MethodPost, "http://10.10.0.1/login", url.Values{"code": {"ABCD2345"}}.Encode())
	w := do(s, http.MethodPost, "http://10.10.0.1/pause", "")
	page := w.Body.String()
	if len(w.Result().Cookies()) != 0 || !strings.Contains(page, "Tikè sa a pa valid ankò.") || strings.Contains(page, "/continue") ||
		!strings.Contains(page, `action="/login"`) {
		t.Fatalf("Pause past valid_until: cookies %v, page:\n%s", w.Result().Cookies(), page)
	}
}

// A POST must come from the portal's page: its Origin, or its Referer if it
// has no Origin, is http://10.10.0.1. Another site cannot log a device in,
// pause it or continue it.
func TestPostOrigin(t *testing.T) {
	code := url.Values{"code": {"ABCD2345"}}.Encode()
	cookie := &http.Cookie{Name: codeCookie, Value: "ABCD2345"}
	for _, c := range []struct {
		name   string
		header http.Header
		want   int // of the login; 403 for all three if refused
	}{
		{"right Origin", http.Header{"Origin": {"http://10.10.0.1"}}, http.StatusSeeOther},
		{"right Origin, other Referer", http.Header{"Origin": {"http://10.10.0.1"}, "Referer": {"http://evil.example/"}}, http.StatusSeeOther},
		{"no Origin, right Referer", http.Header{"Referer": {"http://10.10.0.1/"}}, http.StatusSeeOther},
		{"other Origin", http.Header{"Origin": {"http://evil.example"}}, http.StatusForbidden},
		{"other Origin, right Referer", http.Header{"Origin": {"http://evil.example"}, "Referer": {"http://10.10.0.1/"}}, http.StatusForbidden},
		{"Origin null", http.Header{"Origin": {"null"}}, http.StatusForbidden},
		{"HTTPS Origin", http.Header{"Origin": {"https://10.10.0.1"}}, http.StatusForbidden},
		{"Origin with another port", http.Header{"Origin": {"http://10.10.0.1:8080"}}, http.StatusForbidden},
		{"no Origin, other Referer", http.Header{"Referer": {"http://evil.example/http://10.10.0.1/"}}, http.StatusForbidden},
		{"no Origin, Referer of a subdomain", http.Header{"Referer": {"http://10.10.0.1.evil.example/"}}, http.StatusForbidden},
		{"neither", http.Header{}, http.StatusForbidden},
	} {
		s := newServer()
		f := s.sessions.(*fakeSessions)
		f.usage = true
		ip := netip.MustParseAddr("10.10.0.100")

		if w := doFrom(s, c.header, http.MethodPost, "http://10.10.0.1/login", code); w.Code != c.want {
			t.Errorf("%s: login %d, want %d", c.name, w.Code, c.want)
		}
		if c.want == http.StatusForbidden && (f.loggedIn[ip] || len(s.failures[ip]) != 0) {
			t.Errorf("%s: the refused login logged in, or counted as a failure", c.name)
		}

		f.loggedIn[ip] = true
		w := doFrom(s, c.header, http.MethodPost, "http://10.10.0.1/pause", "")
		if refused := w.Code == http.StatusForbidden; refused != (c.want == http.StatusForbidden) || refused != f.loggedIn[ip] {
			t.Errorf("%s: pause %d, still logged in %v", c.name, w.Code, f.loggedIn[ip])
		}

		delete(f.loggedIn, ip)
		w = doFrom(s, c.header, http.MethodPost, "http://10.10.0.1/continue", "", cookie)
		if w.Code != c.want || f.loggedIn[ip] != (c.want != http.StatusForbidden) {
			t.Errorf("%s: continue %d, want %d; logged in %v", c.name, w.Code, c.want, f.loggedIn[ip])
		}
	}
	// A GET needs neither.
	if w := doFrom(newServer(), http.Header{}, http.MethodGet, "http://10.10.0.1/", ""); w.Code != http.StatusOK {
		t.Fatalf("GET / without Origin or Referer: %d, want 200", w.Code)
	}
}
