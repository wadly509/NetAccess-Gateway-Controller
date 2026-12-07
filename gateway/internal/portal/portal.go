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
	"sync"
	"time"

	"netaccess/gateway/internal/session"
)

// Sessions logs devices in. *session.Manager implements it.
type Sessions interface {
	Login(code string, ip netip.Addr, mac net.HardwareAddr) error
	Status(ip netip.Addr) (session.Status, bool)
}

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
	switch {
	case r.URL.Path == "/" && r.Method == http.MethodGet:
		s.render(w, ip, "")
	case r.URL.Path == "/login" && r.Method == http.MethodPost:
		s.login(w, r, ip)
	default:
		http.NotFound(w, r)
	}
}

const msgFailed = "Gen yon pwoblèm. Eseye ankò."

// Each IP may fail to log in maxFailures times per failureWindow, which makes
// guessing ticket codes impractical.
const (
	maxFailures   = 5
	failureWindow = time.Minute
)

func (s *Server) login(w http.ResponseWriter, r *http.Request, ip netip.Addr) {
	mac, err := s.lookupMAC(ip)
	if err != nil {
		log.Printf("portal: %v", err)
		s.render(w, ip, msgFailed)
		return
	}
	attempt, ok := s.countAttempt(ip)
	if !ok {
		s.render(w, ip, "Twòp kòd ki pa bon. Tann 1 minit epi eseye ankò.")
		return
	}
	err = s.sessions.Login(r.PostFormValue("code"), ip, mac)
	switch {
	case err == nil:
		s.forgetAttempt(ip, attempt)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case errors.Is(err, session.ErrInvalidTicket):
		s.render(w, ip, "Kòd sa a pa bon.")
	case errors.Is(err, session.ErrTicketExpired):
		s.render(w, ip, "Tikè sa a ekspire.")
	case errors.Is(err, session.ErrQuotaExceeded):
		s.render(w, ip, "Tikè sa a fin itilize tout done li.")
	case errors.Is(err, session.ErrTicketRevoked):
		s.render(w, ip, "Tikè sa a anile.")
	case errors.Is(err, session.ErrTicketNotValid):
		s.render(w, ip, "Tikè sa a pa valid ankò.")
	case errors.Is(err, session.ErrGatewayRevoked):
		s.render(w, ip, "Gateway sa a pa aktive.")
	default:
		log.Printf("portal: login from %s: %v", ip, err)
		s.render(w, ip, msgFailed)
	}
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
	Minutes  int   // time left
	UsedMB   int64 // data used
	DataMB   int   // data limit, 0 means unlimited
}

func (s *Server) render(w http.ResponseWriter, ip netip.Addr, errMsg string) {
	data := pageData{Error: errMsg}
	if st, ok := s.sessions.Status(ip); ok {
		data.LoggedIn = true
		data.Minutes = int(math.Ceil(time.Until(st.ExpiresAt).Minutes()))
		data.UsedMB = st.BytesUsed >> 20
		data.DataMB = st.DataMB
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := page.Execute(w, data); err != nil {
		log.Printf("portal: render: %v", err)
	}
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
.error{color:#b42318}
</style>
</head>
<body>
<main>
{{if .LoggedIn}}
<h1>Ou konekte ✓</h1>
<p>Tan ki rete: <b>{{.Minutes}} minit</b></p>
<p>Done itilize: <b>{{.UsedMB}} MB{{if .DataMB}} / {{.DataMB}} MB{{end}}</b></p>
{{else}}
<h1>Byenvini sou WiFi a</h1>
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
