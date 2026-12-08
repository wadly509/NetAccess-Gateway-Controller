package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

// The site page lists this many batches.
const pageBatches = 20

// skewAlert is the clock skew from which the dashboard warns (section 4.5).
const skewAlert = time.Minute

// siteLocation returns the time zone of a site, or UTC if it is unknown.
func siteLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Sites

type siteRow struct {
	store.SiteInfo
	Online int // active gateways connected
}

func (s *Server) sitesPage(w http.ResponseWriter, r *http.Request, p *page) {
	s.renderSites(w, r, p, http.StatusOK, "")
}

func (s *Server) renderSites(w http.ResponseWriter, r *http.Request, p *page, status int, name string) {
	sites, err := s.store.Sites(r.Context(), p.User.OrganizationID)
	if err != nil {
		s.pageFail(w, r, p, "sites", err)
		return
	}
	rows := make([]siteRow, len(sites))
	for i, site := range sites {
		rows[i].SiteInfo = site
		for _, id := range site.Active {
			if s.hub.Online(id) {
				rows[i].Online++
			}
		}
	}
	p.Title, p.Nav = "Sit yo", "sites"
	p.Data = struct {
		Sites []siteRow
		Name  string // typed in the form
	}{rows, name}
	s.render(w, r, status, "sites", p)
}

func (s *Server) createSitePage(w http.ResponseWriter, r *http.Request, p *page) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || len(name) > 100 {
		p.Error = "Bay sit la yon non (100 karaktè pou pi plis)."
		s.renderSites(w, r, p, http.StatusBadRequest, name)
		return
	}
	site, err := s.store.CreateSite(r.Context(), p.User, name)
	if err != nil {
		s.pageFail(w, r, p, "create site", err)
		return
	}
	http.Redirect(w, r, "/sites/"+site.ID, http.StatusSeeOther)
}

// findSite returns the site of the path, or answers 404.
func (s *Server) findSite(w http.ResponseWriter, r *http.Request, p *page) (store.SiteInfo, bool) {
	id := r.PathValue("id")
	if uuidRE.MatchString(id) {
		site, err := s.store.Site(r.Context(), p.User.OrganizationID, id)
		if err == nil {
			return site, true
		}
		if !errors.Is(err, store.ErrNotFound) {
			s.pageFail(w, r, p, "site", err)
			return store.SiteInfo{}, false
		}
	}
	s.pageError(w, r, p, http.StatusNotFound, "Sit sa a pa egziste.")
	return store.SiteInfo{}, false
}

// The site page: its gateways, and its ticket batches.

type gatewayForm struct{ Name, Error string }

type batchForm struct{ PlanID, Count, ValidUntil, Error string }

type siteData struct {
	Site        store.SiteInfo
	Loc         *time.Location
	Gateways    gatewayList
	Plans       []store.Plan
	Batches     []store.BatchInfo
	GatewayForm gatewayForm
	BatchForm   batchForm
}

func (s *Server) sitePage(w http.ResponseWriter, r *http.Request, p *page) {
	site, ok := s.findSite(w, r, p)
	if ok {
		s.renderSite(w, r, p, http.StatusOK, site, gatewayForm{}, batchForm{Count: "10"})
	}
}

func (s *Server) renderSite(w http.ResponseWriter, r *http.Request, p *page, status int, site store.SiteInfo, gf gatewayForm, bf batchForm) {
	ctx, org := r.Context(), p.User.OrganizationID
	d := siteData{Site: site, Loc: siteLocation(site.Timezone), GatewayForm: gf, BatchForm: bf}
	gateways, err := s.store.SiteGateways(ctx, org, site.ID)
	if err == nil {
		d.Gateways = s.gatewayList(site.ID, gateways, d.Loc)
		d.Plans, err = s.store.Plans(ctx, org)
	}
	if err == nil {
		d.Batches, err = s.store.SiteBatches(ctx, org, site.ID, pageBatches)
	}
	if err != nil {
		s.pageFail(w, r, p, "site", err)
		return
	}
	p.Title, p.Nav, p.Data = site.Name, "sites", d
	s.render(w, r, status, "site", p)
}

// gatewaysFragment answers with the site's gateways only, which htmx
// reloads.
func (s *Server) gatewaysFragment(w http.ResponseWriter, r *http.Request, p *page) {
	site, ok := s.findSite(w, r, p)
	if !ok {
		return
	}
	gateways, err := s.store.SiteGateways(r.Context(), p.User.OrganizationID, site.ID)
	if err != nil {
		s.pageFail(w, r, p, "gateways", err)
		return
	}
	s.renderTemplate(w, r, http.StatusOK, "site", "gateways", s.gatewayList(site.ID, gateways, siteLocation(site.Timezone)))
}

type gatewayList struct {
	SiteID string
	Rows   []gatewayView
}

// gatewayView is a gateway as its site page shows it.
type gatewayView struct {
	Name, Version, Hostname string
	State                   string // online, offline, pending, expired (its adoption code) or revoked
	Expires                 string // when its adoption code expires, while pending
	Seen                    string // how long ago it was last heard from
	SeenAt                  string // when
	Skew                    string // how far its clock is from the controller's
	SkewAlert               bool
}

func (s *Server) gatewayList(siteID string, gateways []store.Gateway, loc *time.Location) gatewayList {
	now := s.now()
	l := gatewayList{SiteID: siteID, Rows: make([]gatewayView, len(gateways))}
	for i, g := range gateways {
		v := gatewayView{Name: g.Name, Version: g.Version, Hostname: g.Hostname, State: g.Status}
		switch {
		case g.Status == "active" && s.hub.Online(g.ID):
			v.State = "online"
		case g.Status == "active":
			v.State = "offline"
		case g.Status == "pending" && g.AdoptionExpiresAt != nil && !now.Before(*g.AdoptionExpiresAt):
			v.State = "expired"
		}
		if g.Status == "pending" {
			v.Expires = formatWhen(loc, g.AdoptionExpiresAt)
		}
		if g.LastSeenAt != nil {
			v.Seen = formatSpan(max(0, now.Sub(*g.LastSeenAt))) + " de sa"
			v.SeenAt = formatWhen(loc, g.LastSeenAt)
		}
		if g.ClockSkewMS != nil && g.Status == "active" {
			v.Skew, v.SkewAlert = formatSkew(*g.ClockSkewMS)
		}
		l.Rows[i] = v
	}
	return l
}

// formatSkew says how far a gateway's clock is from the controller's, given
// the gateway's minus the controller's, and whether it is far enough to warn.
func formatSkew(ms int64) (string, bool) {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d > -time.Second && d < time.Second:
		return "mwens pase 1 s", false
	case d < 0:
		return formatSpan(-d) + " an reta", -d > skewAlert
	default:
		return formatSpan(d) + " an avans", d > skewAlert
	}
}

func (s *Server) addGatewayPage(w http.ResponseWriter, r *http.Request, p *page) {
	site, ok := s.findSite(w, r, p)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || len(name) > 100 {
		s.renderSite(w, r, p, http.StatusBadRequest, site,
			gatewayForm{name, "Bay gateway a yon non (100 karaktè pou pi plis)."}, batchForm{Count: "10"})
		return
	}
	g, code, command, err := s.newGateway(r.Context(), p.User, site.ID, name)
	if err != nil {
		s.pageFail(w, r, p, "add gateway", err)
		return
	}
	p.Title, p.Nav = "Gateway "+name+" ajoute", "sites"
	p.Data = struct {
		Site                     store.SiteInfo
		Name, Code, Command, Pin string
		Expires                  string
	}{site, name, code, command, s.ctrl.Pin, formatWhen(siteLocation(site.Timezone), g.AdoptionExpiresAt)}
	s.render(w, r, http.StatusCreated, "gateway_added", p)
}

func (s *Server) createBatchPage(w http.ResponseWriter, r *http.Request, p *page) {
	site, ok := s.findSite(w, r, p)
	if !ok {
		return
	}
	f := batchForm{PlanID: r.PostFormValue("plan_id"), Count: strings.TrimSpace(r.PostFormValue("count")),
		ValidUntil: strings.TrimSpace(r.PostFormValue("valid_until"))}
	count, err := strconv.Atoi(f.Count)
	validUntil := s.now().Add(defaultValidity).Truncate(time.Second)
	switch {
	case !uuidRE.MatchString(f.PlanID):
		f.Error = "Chwazi yon plan."
	case err != nil || count < 1 || count > maxBatch:
		f.Error = fmt.Sprintf("Kantite tikè a dwe yon nonm ant 1 ak %d.", maxBatch)
	case f.ValidUntil != "":
		// Valid through the day chosen, in the site's time zone.
		day, err := time.ParseInLocation("2006-01-02", f.ValidUntil, siteLocation(site.Timezone))
		validUntil = day.Add(24*time.Hour - time.Second)
		if err != nil || !validUntil.After(s.now()) {
			f.Error = "Dat limit lan dwe jodi a oswa pita."
		}
	}
	if f.Error == "" {
		var b store.Batch
		b, err = s.newBatch(r.Context(), p.User, site.ID, f.PlanID, count, validUntil)
		switch {
		case err == nil:
			http.Redirect(w, r, "/batches/"+b.ID+"/print", http.StatusSeeOther)
			return
		case errors.Is(err, store.ErrNoPlan):
			f.Error = "Plan sa a pa egziste ankò. Chwazi yon lòt."
		default:
			s.pageFail(w, r, p, "create ticket batch", err)
			return
		}
	}
	s.renderSite(w, r, p, http.StatusBadRequest, site, gatewayForm{}, f)
}

// printPage shows the tickets of a batch, two columns on A4.
func (s *Server) printPage(w http.ResponseWriter, r *http.Request, p *page) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		s.pageError(w, r, p, http.StatusNotFound, "Pakèt tikè sa a pa egziste.")
		return
	}
	b, err := s.store.PrintBatchOf(r.Context(), p.User, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.pageError(w, r, p, http.StatusNotFound, "Pakèt tikè sa a pa egziste.")
		return
	}
	if err != nil {
		s.pageFail(w, r, p, "print batch", err)
		return
	}
	p.Data = struct {
		store.PrintBatch
		Loc *time.Location
	}{b, siteLocation(b.Timezone)}
	s.renderTemplate(w, r, http.StatusOK, "print", "print", p)
}

// Plans

// planForm is a plan as its form shows it: what was typed, or the plan's
// values. The duration is in Unit: min, h or d.
type planForm struct {
	Name, TimeMode, Duration, Unit                               string
	DataMB, DownKbps, UpKbps, PriceHTG, IdlePause, IdleThreshold string
}

var unitMinutes = map[string]int{"min": 1, "h": 60, "d": 24 * 60}

func planFormOf(p store.Plan) planForm {
	f := planForm{Name: p.Name, TimeMode: p.TimeMode, Unit: "min", Duration: strconv.Itoa(p.Minutes),
		DataMB: strconv.Itoa(p.DataMB), DownKbps: strconv.Itoa(p.DownKbps), UpKbps: strconv.Itoa(p.UpKbps),
		PriceHTG: strconv.Itoa(p.PriceHTG), IdlePause: strconv.Itoa(p.IdlePauseMinutes),
		IdleThreshold: strconv.Itoa(p.IdleThresholdKBPerMin)}
	for _, unit := range []string{"d", "h"} {
		if p.Minutes%unitMinutes[unit] == 0 {
			f.Unit, f.Duration = unit, strconv.Itoa(p.Minutes/unitMinutes[unit])
			break
		}
	}
	return f
}

// newPlanForm is the form of a new plan, with the defaults of section 5.
func newPlanForm() planForm {
	return planFormOf(store.Plan{TimeMode: protocol.TimeModeContinuous, Minutes: 60, IdlePauseMinutes: 5, IdleThresholdKBPerMin: 20})
}

// readPlanForm reads the plan form of r. It returns the plan, the form as
// typed, and what is wrong with it, or "".
func readPlanForm(r *http.Request) (store.Plan, planForm, string) {
	f := planForm{}
	for field, v := range map[string]*string{
		"name": &f.Name, "time_mode": &f.TimeMode, "duration": &f.Duration, "unit": &f.Unit,
		"data_mb": &f.DataMB, "down_kbps": &f.DownKbps, "up_kbps": &f.UpKbps, "price_htg": &f.PriceHTG,
		"idle_pause_minutes": &f.IdlePause, "idle_threshold_kb_per_min": &f.IdleThreshold,
	} {
		*v = strings.TrimSpace(r.PostFormValue(field))
	}
	p := store.Plan{Name: f.Name, TimeMode: f.TimeMode}
	if p.Name == "" || len(p.Name) > 100 {
		return p, f, "Bay plan an yon non (100 karaktè pou pi plis)."
	}
	if p.TimeMode != protocol.TimeModeContinuous && p.TimeMode != protocol.TimeModeUsage {
		return p, f, "Chwazi kijan tan an konte."
	}
	n, err := strconv.Atoi(f.Duration)
	unit, ok := unitMinutes[f.Unit]
	p.Minutes = n * unit
	if err != nil || !ok || n < 1 || n > maxMinutes || p.Minutes > maxMinutes {
		return p, f, "Dire a dwe ant 1 minit ak 366 jou."
	}
	for _, c := range []struct {
		label, text string
		to          *int
	}{
		{"Pri a", f.PriceHTG, &p.PriceHTG},
		{"Done a", f.DataMB, &p.DataMB},
		{"Vitès desann lan", f.DownKbps, &p.DownKbps},
		{"Vitès monte a", f.UpKbps, &p.UpKbps},
		{"Kanpe otomatik la", f.IdlePause, &p.IdlePauseMinutes},
		{"Trafik minimòm lan", f.IdleThreshold, &p.IdleThresholdKBPerMin},
	} {
		if c.text == "" {
			continue // 0
		}
		v, err := strconv.Atoi(c.text)
		if err != nil || v < 0 || v > 1_000_000_000 {
			return p, f, c.label + " dwe yon nonm, 0 oswa plis."
		}
		*c.to = v
	}
	return p, f, ""
}

func (s *Server) plansPage(w http.ResponseWriter, r *http.Request, p *page) {
	s.renderPlans(w, r, p, http.StatusOK, newPlanForm())
}

func (s *Server) renderPlans(w http.ResponseWriter, r *http.Request, p *page, status int, f planForm) {
	plans, err := s.store.Plans(r.Context(), p.User.OrganizationID)
	if err != nil {
		s.pageFail(w, r, p, "plans", err)
		return
	}
	p.Title, p.Nav = "Plan yo", "plans"
	p.Data = struct {
		Plans []store.Plan
		Form  planForm
	}{plans, f}
	s.render(w, r, status, "plans", p)
}

func (s *Server) createPlanPage(w http.ResponseWriter, r *http.Request, p *page) {
	plan, f, msg := readPlanForm(r)
	if msg != "" {
		p.Error = msg
		s.renderPlans(w, r, p, http.StatusBadRequest, f)
		return
	}
	if _, err := s.store.CreatePlan(r.Context(), p.User, plan); err != nil {
		s.pageFail(w, r, p, "create plan", err)
		return
	}
	s.hub.PlansChanged()
	http.Redirect(w, r, "/plans", http.StatusSeeOther)
}

type planData struct {
	ID, Name string
	Form     planForm
}

func (s *Server) planPage(w http.ResponseWriter, r *http.Request, p *page) {
	id := r.PathValue("id")
	plans, err := s.store.Plans(r.Context(), p.User.OrganizationID)
	if err != nil {
		s.pageFail(w, r, p, "plan", err)
		return
	}
	for _, plan := range plans {
		if plan.ID == id {
			p.Title, p.Nav, p.Data = "Modifye "+plan.Name, "plans", planData{plan.ID, plan.Name, planFormOf(plan)}
			s.render(w, r, http.StatusOK, "plan", p)
			return
		}
	}
	s.pageError(w, r, p, http.StatusNotFound, "Plan sa a pa egziste.")
}

func (s *Server) updatePlanPage(w http.ResponseWriter, r *http.Request, p *page) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		s.pageError(w, r, p, http.StatusNotFound, "Plan sa a pa egziste.")
		return
	}
	plan, f, msg := readPlanForm(r)
	if msg != "" {
		p.Title, p.Nav, p.Error, p.Data = "Modifye plan an", "plans", msg, planData{id, f.Name, f}
		s.render(w, r, http.StatusBadRequest, "plan", p)
		return
	}
	_, err := s.store.UpdatePlan(r.Context(), p.User, id, func(old *store.Plan) error {
		plan.ID, plan.CreatedAt = old.ID, old.CreatedAt
		*old = plan
		return nil
	})
	switch {
	case errors.Is(err, store.ErrNoPlan):
		s.pageError(w, r, p, http.StatusNotFound, "Plan sa a pa egziste.")
	case err != nil:
		s.pageFail(w, r, p, "update plan", err)
	default:
		s.hub.PlansChanged()
		http.Redirect(w, r, "/plans", http.StatusSeeOther)
	}
}

// Tickets

// ticketView is a ticket as its page shows it.
type ticketView struct {
	store.Ticket
	SiteName            string
	Loc                 *time.Location
	Status, StatusClass string
	Ends                *time.Time // when a continuous ticket's time runs out
}

func (s *Server) ticketView(t store.Ticket, site store.SiteInfo) ticketView {
	v := ticketView{Ticket: t, SiteName: site.Name, Loc: siteLocation(site.Timezone)}
	st := protocol.TicketState{TimeMode: t.TimeMode, Minutes: t.Minutes, DataMB: t.DataMB, ValidUntil: t.ValidUntil,
		Revoked: t.RevokedAt != nil, BytesUsed: t.BytesUsed, SecondsUsed: t.SecondsUsed}
	if t.ActivatedAt != nil {
		st.ActivatedAt = *t.ActivatedAt
		if t.TimeMode == protocol.TimeModeContinuous {
			ends := t.ActivatedAt.Add(time.Duration(t.Minutes) * time.Minute)
			v.Ends = &ends
		}
	}
	v.StatusClass = "done"
	switch st.Refusal(s.now()) {
	case protocol.EndRevoked:
		v.Status, v.StatusClass = "Anile", "revoked"
	case protocol.EndQuota:
		v.Status = "Done yo fini"
	case protocol.EndExpired:
		v.Status = "Tan an fini"
	case protocol.RefusedValidUntil:
		v.Status = "Dat limit lan pase"
	case protocol.RefusedTimeMode:
		v.Status = "Mòd tan enkoni"
	case "":
		if t.ActivatedAt == nil {
			v.Status, v.StatusClass = "Poko itilize", "new"
		} else {
			v.Status, v.StatusClass = "Ap itilize", "active"
		}
	}
	return v
}

func (s *Server) ticketsPage(w http.ResponseWriter, r *http.Request, p *page) {
	query := strings.TrimSpace(r.URL.Query().Get("code"))
	d := struct {
		Query  string
		Ticket *ticketView
	}{Query: query}
	p.Title, p.Nav, p.Data = "Tikè", "tickets", &d
	status := http.StatusOK
	if code := normalizeCode(query); code != "" {
		t, err := s.store.Ticket(r.Context(), p.User.OrganizationID, code)
		var site store.SiteInfo
		if err == nil {
			site, err = s.store.Site(r.Context(), p.User.OrganizationID, t.SiteID)
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
			status, p.Error = http.StatusNotFound, "Pa gen tikè ak kòd "+query+"."
		case err != nil:
			s.pageFail(w, r, p, "ticket", err)
			return
		default:
			v := s.ticketView(t, site)
			p.Title, d.Ticket = "Tikè "+formatCode(t.Code), &v
		}
	}
	s.render(w, r, status, "tickets", p)
}

func (s *Server) revokeTicketPage(w http.ResponseWriter, r *http.Request, p *page) {
	code := ticketCode(r)
	_, err := s.cancelTicket(r.Context(), p.User, code)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.pageError(w, r, p, http.StatusNotFound, "Tikè sa a pa egziste.")
	case err != nil && !errors.Is(err, store.ErrTicketRevoked):
		s.pageFail(w, r, p, "revoke ticket", err)
	default:
		// Revoked now or already: its page says so.
		http.Redirect(w, r, "/tickets?code="+url.QueryEscape(code), http.StatusSeeOther)
	}
}
