package api

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the sites' time zones, on systems without tzdata

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
)

// The dashboard (docs/controller-konsepsyon.md, stage 7): pages made with
// html/template, and htmx, all in the binary. It uses the store and the
// helpers of the API.

//go:embed web
var webFS embed.FS

const (
	// loginCSRFCookie holds the CSRF token of the login form, before there is
	// a session. __Host- keeps other sites of the domain from setting it.
	loginCSRFCookie = "__Host-netaccess_login"
	maxFormSize     = 64 << 10
)

// csp lets pages load only the dashboard's own scripts and styles, and keeps
// other sites from framing them.
const csp = "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'; base-uri 'none'"

func (s *Server) routeDashboard() {
	all := []string{"owner", "admin", "seller"}
	admins := []string{"owner", "admin"}
	route := func(pattern string, h func(http.ResponseWriter, *http.Request, *page), roles []string) {
		s.mux.HandleFunc(pattern, s.withPage(h, roles...))
	}
	s.mux.HandleFunc("GET /static/{name}", serveStatic)
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("POST /login", s.loginSubmit)
	route("POST /logout", s.logoutSubmit, all)
	route("GET /{$}", func(w http.ResponseWriter, r *http.Request, _ *page) {
		http.Redirect(w, r, "/sites", http.StatusSeeOther)
	}, all)
	route("GET /sites", s.sitesPage, all)
	route("POST /sites", s.createSitePage, admins)
	route("GET /sites/{id}", s.sitePage, all)
	route("GET /sites/{id}/gateways", s.gatewaysFragment, all)
	route("POST /sites/{id}/gateways", s.addGatewayPage, admins)
	route("POST /sites/{id}/batches", s.createBatchPage, all)
	route("GET /batches/{id}/print", s.printPage, all)
	route("GET /plans", s.plansPage, all)
	route("POST /plans", s.createPlanPage, admins)
	route("GET /plans/{id}", s.planPage, admins)
	route("POST /plans/{id}", s.updatePlanPage, admins)
	route("GET /tickets", s.ticketsPage, all)
	route("POST /tickets/{code}/revoke", s.revokeTicketPage, admins)
}

// page is what every page template gets.
type page struct {
	Title string
	Nav   string // menu entry of the page
	User  store.User
	CSRF  string // token of the page's forms
	Error string
	Data  any
}

// Admin reports whether the user may change sites, gateways, plans and
// tickets, and not only sell tickets.
func (p page) Admin() bool { return p.User.Role == "owner" || p.User.Role == "admin" }

// withPage serves h to logged-in users with one of the given roles; others
// go to the login page. A request other than GET must carry the session's
// CSRF token.
func (s *Server) withPage(h func(http.ResponseWriter, *http.Request, *page), roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, session, err := s.sessionUser(r)
		if errors.Is(err, store.ErrNotFound) {
			if r.Header.Get("HX-Request") != "" {
				// htmx would put the login page inside the page.
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		p := &page{User: user, CSRF: csrfToken(session)}
		if err != nil {
			s.pageFail(w, r, p, r.URL.Path, err)
			return
		}
		if r.Method != http.MethodGet {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormSize)
			if !sameToken(r.PostFormValue("csrf"), p.CSRF) {
				s.pageError(w, r, p, http.StatusForbidden, "Fòm sa a pa gen bon jeton sekirite a. Rechaje paj la epi eseye ankò.")
				return
			}
		}
		if !slices.Contains(roles, user.Role) {
			s.pageError(w, r, p, http.StatusForbidden, "Wòl ou pa pèmèt ou fè sa.")
			return
		}
		h(w, r, p)
	}
}

// csrfToken is the CSRF token of the session whose cookie has the value
// session. Only who has the cookie can compute it, and it changes with each
// login, so the dashboard keeps nothing for it.
func csrfToken(session string) string {
	mac := hmac.New(sha256.New, []byte(session))
	mac.Write([]byte("netaccess csrf"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func sameToken(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.sessionUser(r); err == nil {
		http.Redirect(w, r, "/sites", http.StatusSeeOther)
		return
	}
	s.renderLogin(w, r, http.StatusOK, "", "")
}

// renderLogin shows the login form, with the token of the login cookie,
// which it sets if needed (a double-submit token: there is no session yet).
func (s *Server) renderLogin(w http.ResponseWriter, r *http.Request, status int, email, msg string) {
	var token string
	if c, err := r.Cookie(loginCSRFCookie); err == nil && c.Value != "" {
		token = c.Value
	} else {
		token = auth.NewToken()
		http.SetCookie(w, &http.Cookie{Name: loginCSRFCookie, Value: token, Path: "/",
			HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	}
	s.render(w, r, status, "login", &page{Title: "Konekte", CSRF: token, Error: msg, Data: email})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormSize)
	email := strings.TrimSpace(r.PostFormValue("email"))
	c, err := r.Cookie(loginCSRFCookie)
	if err != nil || !sameToken(r.PostFormValue("csrf"), c.Value) {
		s.renderLogin(w, r, http.StatusForbidden, email, "Paj la te ekspire. Antre imèl ak modpas ou ankò.")
		return
	}
	ip, err := clientIP(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, err = s.logIn(w, r, ip, email, r.PostFormValue("password"))
	switch {
	case errors.Is(err, errTooManyLogins):
		w.Header().Set("Retry-After", "60")
		s.renderLogin(w, r, http.StatusTooManyRequests, email, "Twòp tantativ ki echwe. Tann yon minit epi eseye ankò.")
	case errors.Is(err, errWrongPassword):
		s.renderLogin(w, r, http.StatusUnauthorized, email, "Imèl la oswa modpas la pa bon.")
	case err != nil:
		log.Printf("dashboard: login: %v", err)
		s.renderLogin(w, r, http.StatusInternalServerError, email, "Gen yon pwoblèm sou sèvè a. Eseye ankò.")
	default:
		http.Redirect(w, r, "/sites", http.StatusSeeOther)
	}
}

func (s *Server) logoutSubmit(w http.ResponseWriter, r *http.Request, p *page) {
	if err := s.endSession(w, r); err != nil {
		s.pageFail(w, r, p, "logout", err)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// Templates. Each page is the layout and the page's own file, in a template
// set of its own, since every page defines "content".

var templateFuncs = template.FuncMap{
	"static":       staticURL,
	"role":         roleName,
	"gatewayState": gatewayStateName,
	"when":         formatWhen,
	"date":         formatDate,
	"code":         formatCode,
	"htg":          func(n int) string { return fmt.Sprintf("%d HTG", n) },
	"duration":     formatMinutes,
	"seconds":      formatSeconds,
	"mb":           formatMB,
	"kbps":         formatKbps,
	"bytes":        formatBytes,
}

var pageTemplates = parsePages()

func parsePages() map[string]*template.Template {
	base := template.Must(template.New("").Funcs(templateFuncs).ParseFS(webFS, "web/layout.html"))
	files, err := fs.Glob(webFS, "web/pages/*.html")
	if err != nil {
		panic(err)
	}
	pages := map[string]*template.Template{}
	for _, f := range files {
		pages[strings.TrimSuffix(path.Base(f), ".html")] = template.Must(template.Must(base.Clone()).ParseFS(webFS, f))
	}
	return pages
}

// render answers with a page in the layout.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, p *page) {
	s.renderTemplate(w, r, status, name, "layout", p)
}

// renderTemplate answers with the template tmpl of the page name.
func (s *Server) renderTemplate(w http.ResponseWriter, r *http.Request, status int, name, tmpl string, data any) {
	var buf bytes.Buffer
	if err := pageTemplates[name].ExecuteTemplate(&buf, tmpl, data); err != nil {
		log.Printf("dashboard: page %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store") // pages show private data, also after logout
	writeMaybeGzip(w, r, status, buf.Bytes())
}

// pageError answers with a page that says what went wrong.
func (s *Server) pageError(w http.ResponseWriter, r *http.Request, p *page, status int, msg string) {
	p.Title, p.Error, p.Data = "Sa pa ka fèt", msg, nil
	if status == http.StatusNotFound {
		p.Title = "Nou pa jwenn paj sa a"
	}
	s.render(w, r, status, "error", p)
}

// pageFail logs an internal error and says so.
func (s *Server) pageFail(w http.ResponseWriter, r *http.Request, p *page, what string, err error) {
	log.Printf("dashboard: %s: %v", what, err)
	s.pageError(w, r, p, http.StatusInternalServerError, "Gen yon pwoblèm sou sèvè a. Eseye ankò nan yon ti moman.")
}

// writeMaybeGzip writes body, gzipped if the browser takes it: on 3G, gzip
// makes pages several times faster.
func writeMaybeGzip(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	w.Header().Add("Vary", "Accept-Encoding")
	if len(body) < 1024 || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.WriteHeader(status)
		w.Write(body)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	gz := gzip.NewWriter(w)
	gz.Write(body)
	gz.Close()
}

// Static files: htmx, the style sheet and the print button. Their URLs carry
// a hash of their content, so browsers keep them for a year and fetch them
// again only when they change.

type asset struct {
	body, gzipped []byte
	contentType   string
	version       string
}

var assets = loadAssets()

func loadAssets() map[string]asset {
	entries, err := fs.ReadDir(webFS, "web/static")
	if err != nil {
		panic(err)
	}
	m := map[string]asset{}
	for _, e := range entries {
		body, err := webFS.ReadFile("web/static/" + e.Name())
		if err != nil {
			panic(err)
		}
		var gz bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
		zw.Write(body)
		zw.Close()
		sum := sha256.Sum256(body)
		m[e.Name()] = asset{body: body, gzipped: gz.Bytes(),
			contentType: mime.TypeByExtension(path.Ext(e.Name())), version: hex.EncodeToString(sum[:6])}
	}
	return m
}

func staticURL(name string) string {
	return "/static/" + name + "?v=" + assets[name].version
}

func serveStatic(w http.ResponseWriter, r *http.Request) {
	a, ok := assets[r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.contentType)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Accept-Encoding")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.Write(a.gzipped)
		return
	}
	w.Write(a.body)
}

// Formatting, in Haitian Creole.

var months = [...]string{"janvye", "fevriye", "mas", "avril", "me", "jen", "jiyè", "out", "septanm", "oktòb", "novanm", "desanm"}

// timeOf returns t, a time.Time or a *time.Time, and false for a nil pointer.
func timeOf(t any) (time.Time, bool) {
	switch t := t.(type) {
	case time.Time:
		return t, true
	case *time.Time:
		if t != nil {
			return *t, true
		}
	}
	return time.Time{}, false
}

// formatDate formats a time as a date in loc: "7 desanm 2026".
func formatDate(loc *time.Location, t any) string {
	tt, ok := timeOf(t)
	if !ok {
		return ""
	}
	tt = tt.In(loc)
	return fmt.Sprintf("%d %s %d", tt.Day(), months[tt.Month()-1], tt.Year())
}

// formatWhen formats a time in loc: "7 desanm 2026 14:05".
func formatWhen(loc *time.Location, t any) string {
	tt, ok := timeOf(t)
	if !ok {
		return ""
	}
	return formatDate(loc, tt) + tt.In(loc).Format(" 15:04")
}

// formatCode shows a code of 8 characters in two groups, as printed.
func formatCode(code string) string {
	if len(code) != 8 {
		return code
	}
	return code[:4] + "-" + code[4:]
}

// formatMinutes formats a duration given in minutes: "30 minit", "2 è", "7 jou".
func formatMinutes(m int) string {
	switch {
	case m >= 24*60 && m%(24*60) == 0:
		return fmt.Sprintf("%d jou", m/(24*60))
	case m >= 60 && m%60 == 0:
		return fmt.Sprintf("%d è", m/60)
	case m > 60:
		return fmt.Sprintf("%d è %d min", m/60, m%60)
	default:
		return fmt.Sprintf("%d minit", m)
	}
}

// formatSeconds formats a time used: "45 s", "12 minit", "1 è 30 min".
func formatSeconds(n int64) string {
	if n < 60 {
		return fmt.Sprintf("%d s", n)
	}
	return formatMinutes(int(n / 60))
}

// formatSpan formats a length of time, roughly: "25 s", "3 min", "2 è", "4 jou".
func formatSpan(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d è", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d jou", int(d/(24*time.Hour)))
	}
}

func formatMB(n int) string {
	switch {
	case n == 0:
		return "san limit"
	case n >= 1024 && n%1024 == 0:
		return fmt.Sprintf("%d GB", n/1024)
	default:
		return fmt.Sprintf("%d MB", n)
	}
}

func formatKbps(n int) string {
	switch {
	case n == 0:
		return "san limit"
	case n >= 1000 && n%1000 == 0:
		return fmt.Sprintf("%d Mbps", n/1000)
	default:
		return fmt.Sprintf("%d kbps", n)
	}
}

func formatBytes(n int64) string {
	switch {
	case n < 1<<20:
		return fmt.Sprintf("%d KB", n>>10)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
}

func roleName(role string) string {
	switch role {
	case "owner":
		return "pwopriyetè"
	case "seller":
		return "vandè"
	}
	return role
}

func gatewayStateName(state string) string {
	switch state {
	case "online":
		return "An liy"
	case "offline":
		return "Pa an liy"
	case "pending":
		return "Ap tann adopsyon"
	case "expired":
		return "Kòd adopsyon an ekspire"
	case "revoked":
		return "Anile"
	}
	return state
}
