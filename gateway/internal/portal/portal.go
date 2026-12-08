// Package portal serves the captive portal: it sends every web request from a
// device that is not logged in to the login page, and logs devices in with a
// ticket code.
package portal

import (
	"errors"
	"html/template"
	"log"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"netaccess/gateway/internal/session"
)

// Sessions logs devices in. *session.Manager implements it.
type Sessions interface {
	Login(code string, ip netip.Addr, mac net.HardwareAddr) error
	Status(ip netip.Addr) (session.Status, bool)
	Pause(ip netip.Addr) (session.Paused, error)
	Resumable(code string) (session.Paused, bool)
}

// codeCookie remembers the code of a paused ticket, for the Continue button
// (section 4.6). The portal is plain HTTP, so it travels in the clear on the
// WiFi, like the code typed in the login form.
const codeCookie = "code"

type Server struct {
	lanIP     netip.Addr
	sessions  Sessions
	lookupMAC func(netip.Addr) (net.HardwareAddr, error)
	now       func() time.Time

	mu       sync.Mutex
	failures map[netip.Addr][]time.Time // recent failed logins per IP
}

func New(lanIP netip.Addr, sessions Sessions, lookupMAC func(netip.Addr) (net.HardwareAddr, error)) *Server {
	return &Server{lanIP: lanIP, sessions: sessions, lookupMAC: lookupMAC, now: time.Now, failures: map[netip.Addr][]time.Time{}}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	// A request for any other host was redirected here by the firewall. That
	// includes the OS connectivity checks (Android generate_204, Apple
	// hotspot-detect.html, Windows connecttest.txt): answering them with a
	// redirect instead of the expected reply makes the device open the portal.
	if host != s.lanIP.String() {
		w.Header().Set("Cache-Control", "no-store")
		// Close the connection so the device's next check uses a new one,
		// which the firewall no longer redirects once the device is logged in.
		w.Header().Set("Connection", "close")
		http.Redirect(w, r, "http://"+s.lanIP.String()+"/", http.StatusFound)
		return
	}
	addrPort, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ip := addrPort.Addr().Unmap()
	if r.Method == http.MethodPost && !s.sameOrigin(r) {
		http.Error(w, "Demann sa a pa soti nan paj WiFi a.", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/" && r.Method == http.MethodGet:
		s.render(w, r, ip, "")
	case r.URL.Path == "/login" && r.Method == http.MethodPost:
		s.login(w, r, ip, r.PostFormValue("code"))
	case r.URL.Path == "/continue" && r.Method == http.MethodPost:
		c, err := r.Cookie(codeCookie)
		if err != nil {
			s.render(w, r, ip, "Antre kòd tikè a.")
			return
		}
		s.login(w, r, ip, c.Value)
	case r.URL.Path == "/pause" && r.Method == http.MethodPost:
		s.pause(w, r, ip)
	default:
		http.NotFound(w, r)
	}
}

// sameOrigin reports whether a POST comes from the portal's own page: its
// Origin, or its Referer if it has no Origin, is http://<lan_ip>. A page of
// another site must not log a device in, or pause it.
func (s *Server) sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		return origin == "http://"+s.lanIP.String()
	}
	u, err := url.Parse(r.Header.Get("Referer"))
	return err == nil && u.Scheme == "http" && u.Host == s.lanIP.String()
}

const msgFailed = "Gen yon pwoblèm. Eseye ankò."

// Each IP may fail to log in maxFailures times per failureWindow, which makes
// guessing ticket codes impractical.
const (
	maxFailures   = 5
	failureWindow = time.Minute
)

func (s *Server) login(w http.ResponseWriter, r *http.Request, ip netip.Addr, code string) {
	mac, err := s.lookupMAC(ip)
	if err != nil {
		log.Printf("portal: %v", err)
		s.render(w, r, ip, msgFailed)
		return
	}
	attempt, ok := s.countAttempt(ip)
	if !ok {
		s.render(w, r, ip, "Twòp kòd ki pa bon. Tann 1 minit epi eseye ankò.")
		return
	}
	err = s.sessions.Login(code, ip, mac)
	if err == nil {
		s.forgetAttempt(ip, attempt)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	msg := refusal(err)
	if msg == "" {
		log.Printf("portal: login from %s: %v", ip, err)
		msg = msgFailed
	}
	s.render(w, r, ip, msg)
}

// refusal returns what the page says of a refused login, or "" for another
// error.
func refusal(err error) string {
	switch {
	case errors.Is(err, session.ErrInvalidTicket):
		return "Kòd sa a pa bon."
	case errors.Is(err, session.ErrTicketExpired):
		return "Tikè sa a ekspire."
	case errors.Is(err, session.ErrQuotaExceeded):
		return "Tikè sa a fin itilize tout done li."
	case errors.Is(err, session.ErrTicketRevoked):
		return "Tikè sa a anile."
	case errors.Is(err, session.ErrTicketNotValid):
		return "Tikè sa a pa valid ankò."
	case errors.Is(err, session.ErrGatewayRevoked):
		return "Gateway sa a pa aktive."
	}
	return ""
}

// pause pauses the device's session, and keeps its code in a cookie until
// the ticket's valid_until, for the Continue button. The page answers the
// POST itself, so that it shows the time left even if the browser drops the
// cookie. A ticket that cannot open a session again, past its valid_until
// for example, gets neither: the page says why.
func (s *Server) pause(w http.ResponseWriter, r *http.Request, ip netip.Addr) {
	p, err := s.sessions.Pause(ip)
	if err != nil {
		if !errors.Is(err, session.ErrNotPausable) {
			log.Printf("portal: pause from %s: %v", ip, err)
		}
		s.render(w, r, ip, "")
		return
	}
	if p.Refusal != nil {
		msg := refusal(p.Refusal)
		if msg == "" {
			msg = msgFailed
		}
		s.render(w, r, ip, msg)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: codeCookie, Value: p.Code, Path: "/", Expires: p.ValidUntil,
		HttpOnly: true, SameSite: http.SameSiteLaxMode})
	s.show(w, pageData{Paused: true, Minutes: minutes(p.Left)})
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

type pageData struct {
	Error    string
	LoggedIn bool
	Pausable bool  // logged in, in usage mode: the page has a Pause button
	Paused   bool  // a paused ticket: the page has a Continue button
	Minutes  int   // time left
	UsedMB   int64 // data used
	DataMB   int   // data limit, 0 means unlimited
}

// render shows the device's session, or the login form. With the cookie of
// a paused ticket, the form comes after its time left and a Continue button.
func (s *Server) render(w http.ResponseWriter, r *http.Request, ip netip.Addr, errMsg string) {
	data := pageData{Error: errMsg}
	if st, ok := s.sessions.Status(ip); ok {
		data.LoggedIn = true
		data.Pausable = st.Pausable
		data.Minutes = minutes(st.Left)
		data.UsedMB = st.BytesUsed >> 20
		data.DataMB = st.DataMB
	} else if c, err := r.Cookie(codeCookie); err == nil {
		if p, ok := s.sessions.Resumable(c.Value); ok {
			data.Paused = true
			data.Minutes = minutes(p.Left)
		}
	}
	s.show(w, data)
}

func (s *Server) show(w http.ResponseWriter, data pageData) {
	w.Header().Set("Cache-Control", "no-store")
	if err := page.Execute(w, data); err != nil {
		log.Printf("portal: render: %v", err)
	}
}

// minutes rounds a time left up to whole minutes.
func minutes(left time.Duration) int {
	return int(math.Ceil(left.Minutes()))
}

var page = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="ht">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>WiFi</title>
<style>
body{font-family:system-ui,sans-serif;background:#f2f4f7;color:#1d2939;margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center}
main{background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(0,0,0,.08);padding:24px;margin:16px;width:100%;max-width:360px;box-sizing:border-box}
h1{font-size:1.3em;margin:0 0 16px}
input,button{width:100%;box-sizing:border-box;font-size:1.1em;padding:12px;border-radius:8px}
input{border:1px solid #d0d5dd;text-transform:uppercase;letter-spacing:2px;margin-bottom:12px}
button{border:0;background:#1570ef;color:#fff}
button.pause{background:#475467}
form+form{margin-top:16px}
.error{color:#b42318}
</style>
</head>
<body>
<main>
{{if .LoggedIn}}
<h1>Ou konekte ✓</h1>
<p>Tan ki rete: <b>{{.Minutes}} minit</b></p>
<p>Done itilize: <b>{{.UsedMB}} MB{{if .DataMB}} / {{.DataMB}} MB{{end}}</b></p>
{{if .Pausable}}
<p>Kanpe sere tan ki rete a pou pita.</p>
<form method="post" action="/pause"><button class="pause">Kanpe</button></form>
{{end}}
{{else}}
{{if .Paused}}
<h1>Koneksyon an kanpe</h1>
<p>Tan ki rete: <b>{{.Minutes}} minit</b>. Antre kòd ou ankò pou w kontinye.</p>
<form method="post" action="/continue"><button>Kontinye</button></form>
{{else}}
<h1>Byenvini sou WiFi a</h1>
{{end}}
{{with .Error}}<p class="error">{{.}}</p>{{end}}
<form method="post" action="/login">
<input name="code" placeholder="Kòd tikè a" autocomplete="off" autocapitalize="characters" required>
<button>Konekte</button>
</form>
{{end}}
</main>
</body>
</html>
`))
