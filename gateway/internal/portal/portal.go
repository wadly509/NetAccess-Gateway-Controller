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
}

func New(lanIP netip.Addr, sessions Sessions, lookupMAC func(netip.Addr) (net.HardwareAddr, error)) *Server {
	return &Server{lanIP: lanIP, sessions: sessions, lookupMAC: lookupMAC}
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

func (s *Server) login(w http.ResponseWriter, r *http.Request, ip netip.Addr) {
	mac, err := s.lookupMAC(ip)
	if err != nil {
		log.Printf("portal: %v", err)
		s.render(w, ip, msgFailed)
		return
	}
	err = s.sessions.Login(r.PostFormValue("code"), ip, mac)
	switch {
	case err == nil:
		http.Redirect(w, r, "/", http.StatusSeeOther)
	case errors.Is(err, session.ErrInvalidTicket):
		s.render(w, ip, "Kòd sa a pa bon.")
	case errors.Is(err, session.ErrTicketExpired):
		s.render(w, ip, "Tikè sa a ekspire.")
	case errors.Is(err, session.ErrQuotaExceeded):
		s.render(w, ip, "Tikè sa a fin itilize tout done li.")
	default:
		log.Printf("portal: login from %s: %v", ip, err)
		s.render(w, ip, msgFailed)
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
