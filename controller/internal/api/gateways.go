package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

// An adoption code works once, for adoptionTTL (docs/controller-konsepsyon.md, section 2.1).
const adoptionTTL = 24 * time.Hour

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type gatewayResponse struct {
	ID                string          `json:"id"`
	SiteID            string          `json:"site_id"`
	Name              string          `json:"name"`
	Status            string          `json:"status"`
	Online            bool            `json:"online"`
	Version           string          `json:"version,omitempty"`
	Hostname          string          `json:"hostname,omitempty"`
	WANMAC            string          `json:"wan_mac,omitempty"`
	LastSeenAt        *time.Time      `json:"last_seen_at"`
	ClockSkewMS       *int64          `json:"clock_skew_ms"`
	LastHeartbeat     json.RawMessage `json:"last_heartbeat"`
	TicketsRev        int64           `json:"tickets_rev"`      // last tickets.sync the gateway stored
	SiteTicketsRev    int64           `json:"site_tickets_rev"` // last rev of the site's tickets
	AdoptionExpiresAt *time.Time      `json:"adoption_expires_at,omitempty"`
	AdoptedAt         *time.Time      `json:"adopted_at"`
	RevokedAt         *time.Time      `json:"revoked_at"`
}

func (s *Server) gatewayJSON(g store.Gateway) gatewayResponse {
	return gatewayResponse{
		ID: g.ID, SiteID: g.SiteID, Name: g.Name, Status: g.Status, Online: s.hub.Online(g.ID),
		Version: g.Version, Hostname: g.Hostname, WANMAC: g.WANMAC,
		LastSeenAt: g.LastSeenAt, ClockSkewMS: g.ClockSkewMS, LastHeartbeat: g.LastHeartbeat,
		TicketsRev: g.TicketsRev, SiteTicketsRev: g.SiteTicketsRev,
		AdoptionExpiresAt: g.AdoptionExpiresAt, AdoptedAt: g.AdoptedAt, RevokedAt: g.RevokedAt,
	}
}

// readName reads a JSON body {"name": ...}.
func readName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "body must be JSON with a name")
		return "", false
	}
	return strings.TrimSpace(req.Name), true
}

func (s *Server) createSite(w http.ResponseWriter, r *http.Request, user store.User) {
	name, ok := readName(w, r)
	if !ok {
		return
	}
	site, err := s.store.CreateSite(r.Context(), user, name)
	if err != nil {
		s.internalError(w, "create site", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": site.ID, "name": site.Name})
}

// addGateway adds a pending gateway to a site and returns its adoption code,
// with the command that adopts the controller.
func (s *Server) addGateway(w http.ResponseWriter, r *http.Request, user store.User) {
	siteID := r.PathValue("id")
	if !uuidRE.MatchString(siteID) {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	name, ok := readName(w, r)
	if !ok {
		return
	}
	g, shown, command, err := s.newGateway(r.Context(), user, siteID, name)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	if err != nil {
		s.internalError(w, "add gateway", err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		gatewayResponse
		AdoptionCode string `json:"adoption_code"`
		Pin          string `json:"pin,omitempty"`
		AdoptCommand string `json:"adopt_command"`
	}{s.gatewayJSON(g), shown, s.ctrl.Pin, command})
}

// newGateway adds a pending gateway to a site of the user's organization. It
// returns the gateway, its adoption code as shown, and the command that
// adopts the controller with it. The API and the dashboard add gateways with it.
func (s *Server) newGateway(ctx context.Context, user store.User, siteID, name string) (g store.Gateway, code, command string, err error) {
	code = protocol.NewCode(8)
	g, err = s.store.AddGateway(ctx, user, siteID, name, auth.HashToken(code), s.now().Add(adoptionTTL))
	if err != nil {
		return store.Gateway{}, "", "", err
	}
	code = code[:4] + "-" + code[4:]
	command = fmt.Sprintf("sudo netaccess-gateway adopt -controller %s -code %s", s.ctrl.URL, code)
	if s.ctrl.Pin != "" {
		command += " -pin " + s.ctrl.Pin
	}
	return g, code, command, nil
}

func (s *Server) gateway(w http.ResponseWriter, r *http.Request, user store.User) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such gateway")
		return
	}
	g, err := s.store.Gateway(r.Context(), user.OrganizationID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such gateway")
		return
	}
	if err != nil {
		s.internalError(w, "gateway", err)
		return
	}
	writeJSON(w, http.StatusOK, s.gatewayJSON(g))
}

// revokeGateway revokes a gateway and, if it is connected, tells it so.
func (s *Server) revokeGateway(w http.ResponseWriter, r *http.Request, user store.User) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such gateway")
		return
	}
	g, err := s.store.RevokeGateway(r.Context(), user, id, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such gateway")
		return
	case errors.Is(err, store.ErrRevoked):
		writeError(w, http.StatusConflict, "gateway already revoked")
		return
	case err != nil:
		s.internalError(w, "revoke gateway", err)
		return
	}
	s.hub.Revoke(id)
	log.Printf("api: gateway %s revoked by %s", id, user.Email)
	writeJSON(w, http.StatusOK, s.gatewayJSON(g))
}

// adopt gives a gateway its token in exchange for an adoption code.
func (s *Server) adopt(w http.ResponseWriter, r *http.Request) {
	ip, err := clientIP(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Code     string `json:"code"`
		Version  string `json:"version"`
		WANMAC   string `json:"wan_mac"`
		Hostname string `json:"hostname"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "body must be JSON with code, version, wan_mac and hostname")
		return
	}
	if req.WANMAC != "" {
		if _, err := net.ParseMAC(req.WANMAC); err != nil {
			writeError(w, http.StatusBadRequest, "wan_mac is not a MAC address")
			return
		}
	}
	attempt, ok := s.adoptions.countAttempt(ip)
	if !ok {
		log.Printf("api: adopt from %s: refused, too many unknown codes", ip)
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "too many unknown adoption codes, wait a minute")
		return
	}
	code := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(req.Code))
	token := auth.NewToken()
	a, err := s.store.Adopt(r.Context(), auth.HashToken(code), auth.HashToken(token), req.Version, req.Hostname, req.WANMAC, s.now())
	if errors.Is(err, store.ErrNotFound) {
		log.Printf("api: adopt from %s: unknown, used or expired code", ip)
		writeError(w, http.StatusForbidden, "unknown, used or expired adoption code")
		return
	}
	if err != nil {
		s.internalError(w, "adopt", err)
		return
	}
	s.adoptions.forgetAttempt(ip, attempt)
	log.Printf("api: adopt from %s: gateway %s (%s) adopted the controller", ip, a.GatewayID, req.Hostname)
	writeJSON(w, http.StatusOK, map[string]string{
		"gateway_id": a.GatewayID,
		"token":      token,
		"site_name":  a.SiteName,
		"ws_url":     "wss://" + r.Host + "/v1/gateway/ws",
	})
}
