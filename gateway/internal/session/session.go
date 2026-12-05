// Package session logs devices in with tickets, counts their traffic and ends
// their access when the ticket runs out of time or data.
package session

import (
	"context"
	"errors"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"netaccess/gateway/internal/netfw"
	"netaccess/gateway/internal/store"
)

var (
	ErrInvalidTicket  = errors.New("invalid ticket")
	ErrTicketExpired  = errors.New("ticket expired")
	ErrQuotaExceeded  = errors.New("ticket data used up")
	ErrGatewayRevoked = errors.New("gateway revoked by its controller")
)

// Firewall grants and removes client access. *netfw.Firewall implements it.
type Firewall interface {
	Allow(ip netip.Addr, mac net.HardwareAddr, downKbps, upKbps int) error
	Revoke(ip netip.Addr, mac net.HardwareAddr) error
	Usage() (map[netip.Addr]netfw.Usage, error)
}

// Status describes a device's active session.
type Status struct {
	ExpiresAt time.Time
	BytesUsed int64
	DataMB    int // 0 means unlimited
}

type Manager struct {
	mu    sync.Mutex
	store *store.Store
	fw    Firewall
	now   func() time.Time
	// last holds each client's firewall counters at the previous Tick.
	last map[netip.Addr]netfw.Usage
}

func New(st *store.Store, fw Firewall) *Manager {
	return &Manager{store: st, fw: fw, now: time.Now, last: map[netip.Addr]netfw.Usage{}}
}

// Restore allows again the sessions that were active before a restart, and
// ends those whose ticket ran out in the meantime.
func (m *Manager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sessions, err := m.store.ActiveSessions()
	if err != nil {
		return err
	}
	for _, s := range sessions {
		t, err := m.store.Ticket(s.TicketCode)
		if err != nil {
			return err
		}
		if reason := endReason(t, m.now()); reason != "" {
			// The firewall starts empty, so there is nothing to revoke.
			if err := m.store.EndSession(s.ID, m.now(), reason); err != nil {
				return err
			}
			continue
		}
		ip, mac, err := parseClient(s)
		if err != nil {
			return err
		}
		if err := m.fw.Allow(ip, mac, t.DownKbps, t.UpKbps); err != nil {
			return err
		}
		m.last[ip] = netfw.Usage{}
	}
	return nil
}

// Login gives the device at ip and mac access with a ticket code. A ticket
// works on one device at a time: logging in again, for example after a phone
// changed its random MAC, moves the ticket to the new device. A gateway its
// controller revoked refuses every login; active sessions run to their end.
func (m *Manager) Login(code string, ip netip.Addr, mac net.HardwareAddr) error {
	code = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
	m.mu.Lock()
	defer m.mu.Unlock()
	revoked, err := m.store.Revoked()
	if err != nil {
		return err
	}
	if revoked {
		return ErrGatewayRevoked
	}
	t, err := m.store.Ticket(code)
	if errors.Is(err, store.ErrNotFound) {
		return ErrInvalidTicket
	}
	if err != nil {
		return err
	}
	now := m.now()
	switch endReason(t, now) {
	case "expired":
		return ErrTicketExpired
	case "quota":
		return ErrQuotaExceeded
	}
	sessions, err := m.store.ActiveSessions()
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.TicketCode == code || s.MAC == mac.String() || s.IP == ip.String() {
			if err := m.end(s, "replaced"); err != nil {
				return err
			}
		}
	}
	if err := m.fw.Allow(ip, mac, t.DownKbps, t.UpKbps); err != nil {
		return err
	}
	m.last[ip] = netfw.Usage{}
	if _, err := m.store.StartSession(store.Session{TicketCode: code, MAC: mac.String(), IP: ip.String(), StartedAt: now}); err != nil {
		return errors.Join(err, m.fw.Revoke(ip, mac))
	}
	log.Printf("session: %s (%s) logged in with ticket %s", ip, mac, code)
	return nil
}

// Status returns the active session of the device at ip, if there is one.
func (m *Manager) Status(ip netip.Addr) (Status, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sessions, err := m.store.ActiveSessions()
	if err != nil {
		log.Printf("session: status of %s: %v", ip, err)
		return Status{}, false
	}
	for _, s := range sessions {
		if s.IP != ip.String() {
			continue
		}
		t, err := m.store.Ticket(s.TicketCode)
		if err != nil {
			log.Printf("session: status of %s: %v", ip, err)
			return Status{}, false
		}
		return Status{ExpiresAt: t.ExpiresAt(), BytesUsed: t.BytesUsed, DataMB: t.DataMB}, true
	}
	return Status{}, false
}

// Tick adds the traffic counted since the previous call to each session and
// ends the sessions whose ticket ran out of time or data.
func (m *Manager) Tick() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	usage, err := m.fw.Usage()
	if err != nil {
		return err
	}
	sessions, err := m.store.ActiveSessions()
	if err != nil {
		return err
	}
	now := m.now()
	for _, s := range sessions {
		ip, err := netip.ParseAddr(s.IP)
		if err != nil {
			return err
		}
		cur, prev := usage[ip], m.last[ip]
		m.last[ip] = cur
		up, down := delta(cur.Up, prev.Up), delta(cur.Down, prev.Down)
		if up+down > 0 {
			if err := m.store.AddUsage(s, up, down); err != nil {
				return err
			}
		}
		t, err := m.store.Ticket(s.TicketCode)
		if err != nil {
			return err
		}
		if reason := endReason(t, now); reason != "" {
			if err := m.end(s, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run calls Tick every interval until ctx is done.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.Tick(); err != nil {
				log.Printf("session: %v", err)
			}
		}
	}
}

func (m *Manager) end(s store.Session, reason string) error {
	ip, mac, err := parseClient(s)
	if err != nil {
		return err
	}
	if err := m.fw.Revoke(ip, mac); err != nil {
		return err
	}
	delete(m.last, ip)
	log.Printf("session: %s (%s) ended: %s", ip, mac, reason)
	return m.store.EndSession(s.ID, m.now(), reason)
}

// endReason returns why the ticket can no longer be used, or "" if it can.
func endReason(t store.Ticket, now time.Time) string {
	switch {
	case t.Expired(now):
		return "expired"
	case t.QuotaExceeded():
		return "quota"
	}
	return ""
}

// delta returns how much a counter grew. A smaller value means it was reset.
func delta(cur, prev uint64) int64 {
	if cur < prev {
		return int64(cur)
	}
	return int64(cur - prev)
}

func parseClient(s store.Session) (netip.Addr, net.HardwareAddr, error) {
	ip, err := netip.ParseAddr(s.IP)
	if err != nil {
		return netip.Addr{}, nil, err
	}
	mac, err := net.ParseMAC(s.MAC)
	return ip, mac, err
}
