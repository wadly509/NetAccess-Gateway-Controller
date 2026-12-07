// Package session logs devices in with tickets, counts their traffic and ends
// their access when the ticket runs out of time or data.
package session

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"netaccess/gateway/internal/netfw"
	"netaccess/gateway/internal/store"
	"netaccess/protocol"
)

var (
	ErrInvalidTicket  = errors.New("invalid ticket")
	ErrTicketExpired  = errors.New("ticket expired")
	ErrQuotaExceeded  = errors.New("ticket data used up")
	ErrTicketRevoked  = errors.New("ticket revoked")
	ErrTicketNotValid = errors.New("ticket past its valid_until")
	ErrGatewayRevoked = errors.New("gateway revoked by its controller")
	// ErrNotPausable refuses Pause: the device has no session, or its ticket
	// counts time continuously.
	ErrNotPausable = errors.New("no session to pause")
)

// refusals gives the login error for each reason a ticket refuses sessions.
var refusals = map[string]error{
	protocol.EndExpired:        ErrTicketExpired,
	protocol.EndQuota:          ErrQuotaExceeded,
	protocol.EndRevoked:        ErrTicketRevoked,
	protocol.RefusedValidUntil: ErrTicketNotValid,
}

// keepFinished is how long the gateway keeps a finished ticket, so that a
// customer back with an old code learns it expired (section 4.8).
const keepFinished = 30 * 24 * time.Hour

// Firewall grants and removes client access. *netfw.Firewall implements it.
type Firewall interface {
	Allow(ip netip.Addr, mac net.HardwareAddr, downKbps, upKbps int) error
	Revoke(ip netip.Addr, mac net.HardwareAddr) error
	Usage() (map[netip.Addr]netfw.Usage, error)
}

// Status describes a device's active session.
type Status struct {
	Left      time.Duration // time left on the ticket
	BytesUsed int64
	DataMB    int  // 0 means unlimited
	Pausable  bool // usage mode: the device may pause (section 4.6)
}

// Paused describes a ticket in usage mode whose session paused.
type Paused struct {
	Code       string
	Left       time.Duration
	ValidUntil time.Time // zero means no limit
	// Refusal is why the ticket cannot open a session again, such as
	// ErrTicketNotValid past its valid_until, or nil.
	Refusal error
}

type Manager struct {
	mu    sync.Mutex
	store *store.Store
	fw    Firewall
	now   func() time.Time
	// last holds each client's firewall counters at the previous Tick.
	last map[netip.Addr]netfw.Usage
	// counted holds, for each active session, the time up to which its
	// connected seconds are counted.
	counted map[int64]time.Time
	// windows holds each active session's current minute, for the automatic
	// pause.
	windows map[int64]*idleWindow
}

// idleWindow counts a session's traffic in its current minute, and the
// minutes in a row it had less than its ticket's threshold.
type idleWindow struct {
	start   time.Time
	bytes   int64
	minutes int
}

// New returns a manager whose clock is now: time.Now, or a shifted clock for
// tests of a gateway whose clock is wrong. Connected time is measured on its
// monotonic clock all the same.
func New(st *store.Store, fw Firewall, now func() time.Time) *Manager {
	return &Manager{store: st, fw: fw, now: now, last: map[netip.Addr]netfw.Usage{},
		counted: map[int64]time.Time{}, windows: map[int64]*idleWindow{}}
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
			// The firewall starts empty, so there is nothing to revoke. The
			// time the gateway was off does not count.
			if err := m.store.EndSession(s.ID, m.now(), reason, 0); err != nil {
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
		m.track(s.ID, m.now())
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
	if err := refusal(t, now); err != nil {
		return err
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
	id, err := m.store.StartSession(store.Session{TicketCode: code, MAC: mac.String(), IP: ip.String(), StartedAt: now})
	if err != nil {
		return errors.Join(err, m.fw.Revoke(ip, mac))
	}
	m.track(id, now)
	log.Printf("session: %s (%s) logged in with ticket %s", ip, mac, code)
	return nil
}

// track starts counting a session's connected time and idle minutes at now.
func (m *Manager) track(id int64, now time.Time) {
	m.counted[id] = now
	m.windows[id] = &idleWindow{start: now}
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
		now := m.now()
		return Status{Left: timeLeft(t, now.Sub(m.counted[s.ID]), now), BytesUsed: t.BytesUsed, DataMB: t.DataMB,
			Pausable: t.TimeMode == protocol.TimeModeUsage}, true
	}
	return Status{}, false
}

// Pause ends the session of the device at ip with "paused", if its ticket is
// in usage mode: its time stops until it logs in again (section 4.6).
func (m *Manager) Pause(ip netip.Addr) (Paused, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sessions, err := m.store.ActiveSessions()
	if err != nil {
		return Paused{}, err
	}
	for _, s := range sessions {
		if s.IP != ip.String() {
			continue
		}
		t, err := m.store.Ticket(s.TicketCode)
		if err != nil {
			return Paused{}, err
		}
		if t.TimeMode != protocol.TimeModeUsage {
			break
		}
		if err := m.end(s, protocol.EndPaused); err != nil {
			return Paused{}, err
		}
		if t, err = m.store.Ticket(s.TicketCode); err != nil {
			return Paused{}, err
		}
		now := m.now()
		return Paused{Code: t.Code, Left: timeLeft(t, 0, now), ValidUntil: t.ValidUntil, Refusal: refusal(t, now)}, nil
	}
	return Paused{}, ErrNotPausable
}

// Resumable returns the ticket with the code if it is in usage mode and can
// open a session, for the portal's Continue button.
func (m *Manager) Resumable(code string) (Paused, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.store.Ticket(code)
	if err != nil || t.TimeMode != protocol.TimeModeUsage || refusal(t, m.now()) != nil {
		return Paused{}, false
	}
	return Paused{Code: t.Code, Left: timeLeft(t, 0, m.now()), ValidUntil: t.ValidUntil}, true
}

// refusal returns why the ticket cannot open a session, or nil.
func refusal(t store.Ticket, now time.Time) error {
	reason := t.State().Refusal(now)
	if reason == "" {
		return nil
	}
	if err, ok := refusals[reason]; ok {
		return err
	}
	return fmt.Errorf("ticket %s refused: %s", t.Code, reason)
}

// timeLeft returns the time left on a ticket. In usage mode, uncounted is
// the connected time of its session not counted yet.
func timeLeft(t store.Ticket, uncounted time.Duration, now time.Time) time.Duration {
	if t.TimeMode == protocol.TimeModeUsage {
		used := time.Duration(t.SecondsUsed+t.SecondsElsewhere)*time.Second + uncounted
		return max(0, time.Duration(t.Minutes)*time.Minute-used)
	}
	return max(0, t.ExpiresAt().Sub(now))
}

// Tick adds the traffic and connected time counted since the previous call
// to each session, ends the sessions whose ticket ran out of time or data,
// and pauses the idle ones.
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
		if seconds := m.seconds(s.ID, now); up+down+seconds > 0 {
			if err := m.store.AddUsage(s, up, down, seconds); err != nil {
				return err
			}
		}
		t, err := m.store.Ticket(s.TicketCode)
		if err != nil {
			return err
		}
		reason := endReason(t, now)
		if reason == "" && m.idle(s.ID, t, up+down, now) {
			reason = protocol.EndIdle
		}
		if reason != "" {
			if err := m.end(s, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

// idle adds a session's traffic to its current minute, and reports whether
// it had idle_pause_minutes minutes in a row with less than
// idle_threshold_kb_per_min KB, both directions together (section 4.6). A
// minute ends at the first Tick a minute or more after it started. A
// threshold of 0 means no traffic at all. Only usage mode pauses.
func (m *Manager) idle(id int64, t store.Ticket, bytes int64, now time.Time) bool {
	w := m.windows[id]
	if t.TimeMode != protocol.TimeModeUsage || t.IdlePauseMinutes <= 0 || w == nil {
		return false
	}
	w.bytes += bytes
	if now.Sub(w.start) < time.Minute {
		return false
	}
	if w.bytes < max(int64(t.IdleThresholdKBPerMin)<<10, 1) {
		w.minutes++
	} else {
		w.minutes = 0
	}
	w.start, w.bytes = now, 0
	return w.minutes >= t.IdlePauseMinutes
}

// Clean deletes the tickets finished for more than 30 days, with their
// sessions.
func (m *Manager) Clean() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.store.Clean(m.now(), keepFinished)
	if n > 0 {
		log.Printf("session: deleted %d tickets finished for more than %v", n, keepFinished)
	}
	return err
}

// Run calls Tick every interval, and Clean every day, until ctx is done. A
// last Tick then saves the time and traffic counted since the previous one.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	daily := time.NewTicker(24 * time.Hour)
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := m.Tick(); err != nil {
				log.Printf("session: %v", err)
			}
			return
		case <-ticker.C:
			if err := m.Tick(); err != nil {
				log.Printf("session: %v", err)
			}
		case <-daily.C:
			if err := m.Clean(); err != nil {
				log.Printf("session: clean: %v", err)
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
	now := m.now()
	seconds := m.seconds(s.ID, now)
	delete(m.counted, s.ID)
	delete(m.windows, s.ID)
	return m.store.EndSession(s.ID, now, reason, seconds)
}

// seconds returns the whole seconds a session was connected since they were
// last counted. With the real clock, time.Time measures them on the
// monotonic clock, so a change of the system clock does not count (section
// 4.6).
func (m *Manager) seconds(id int64, now time.Time) int64 {
	since, ok := m.counted[id]
	if !ok {
		m.counted[id] = now
		return 0
	}
	n := int64(now.Sub(since) / time.Second)
	m.counted[id] = since.Add(time.Duration(n) * time.Second)
	return n
}

// endReason returns why a session on the ticket must end, or "" if it can go
// on. Past valid_until, a session already open runs until its own limits.
func endReason(t store.Ticket, now time.Time) string {
	switch reason := t.State().Refusal(now); reason {
	case protocol.EndExpired, protocol.EndQuota, protocol.EndRevoked:
		return reason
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
