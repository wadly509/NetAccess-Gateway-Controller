// Package hub serves the WebSocket the gateways open to the controller, and
// knows which gateways are online (docs/controller-konsepsyon.md, sections 1
// and 3).
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

// Store is the data the hub reads and writes. *store.Store implements it.
type Store interface {
	GatewayByToken(ctx context.Context, tokenHash []byte) (store.GatewayAuth, error)
	GatewayHello(ctx context.Context, id, version string, clockSkewMS int64, now time.Time, ticketsRev int64) (store.Hello, error)
	GatewayHeartbeat(ctx context.Context, id string, data []byte, clockSkewMS int64, now time.Time) error
	TicketsPage(ctx context.Context, siteID, gatewayID string, afterRev int64, limit int) ([]store.SyncTicket, error)
	GatewayTicketsAck(ctx context.Context, id string, rev int64) error
	SiteConfig(ctx context.Context, siteID string) (protocol.ConfigPush, error)
	GatewayConfigAck(ctx context.Context, id string, ack protocol.ConfigAck) error
	ApplySessionReport(ctx context.Context, gatewayID string, r protocol.SessionReport, now time.Time) (store.Applied, error)
	ApplyUsageReport(ctx context.Context, gatewayID string, r protocol.UsageReport, now time.Time) (string, error)
}

const (
	helloTimeout = 10 * time.Second
	// heartbeatS is the heartbeat interval given to gateways in welcome.
	heartbeatS = 30
	// A gateway that sends nothing for silenceTimeout, three heartbeats, is
	// offline: its connection is closed.
	silenceTimeout = 90 * time.Second
	writeTimeout   = 10 * time.Second
	// A tickets.sync carries at most ticketsPageSize tickets (section 3.3).
	ticketsPageSize = 1000
	// An events.ack goes after eventsAckBatch events, or at most
	// eventsAckEvery after an event (section 3.3).
	eventsAckBatch = 100
	eventsAckEvery = time.Second
)

type Hub struct {
	store    Store
	now      func() time.Time
	silence  time.Duration
	pageSize int
	ackEvery time.Duration

	mu    sync.Mutex
	conns map[string]*gateway // by gateway ID
}

// gateway is a connected gateway.
type gateway struct {
	id      string
	siteID  string
	conn    *websocket.Conn
	tickets chan struct{} // the site's tickets changed
	config  chan struct{} // the site's config may have changed
}

func New(st Store) *Hub {
	return &Hub{store: st, now: time.Now, silence: silenceTimeout, pageSize: ticketsPageSize, ackEvery: eventsAckEvery, conns: map[string]*gateway{}}
}

// Online reports whether the gateway is connected.
func (h *Hub) Online(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id] != nil
}

// Revoke tells a connected gateway that it was revoked and closes its
// connection. The gateway must already be revoked in the database.
func (h *Hub) Revoke(id string) {
	h.mu.Lock()
	g := h.conns[id]
	h.mu.Unlock()
	if g != nil {
		go revoke(g.conn)
	}
}

// TicketsChanged tells the connected gateways of the site that its tickets
// changed, after the change was committed. Each one gets the tickets it lacks.
func (h *Hub) TicketsChanged(siteID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.conns {
		if g.siteID == siteID {
			select {
			case g.tickets <- struct{}{}:
			default: // already told
			}
		}
	}
}

// ConfigChanged tells the connected gateways of the site that its config
// changed, after the change was committed. Each one gets a config.push.
func (h *Hub) ConfigChanged(siteID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.conns {
		if g.siteID == siteID {
			tell(g.config)
		}
	}
}

// PlansChanged tells every connected gateway that the plans changed, after
// the change was committed. config.push carries the plans: each gateway whose
// site's config_rev went up gets one.
func (h *Hub) PlansChanged() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.conns {
		tell(g.config)
	}
}

func tell(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default: // already told
	}
}

// Shutdown closes every connection with "going away", so the gateways
// reconnect once the controller is back.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	gateways := slices.Collect(maps.Values(h.conns))
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, g := range gateways {
		wg.Go(func() { g.conn.Close(websocket.StatusGoingAway, "controller shutting down") })
	}
	wg.Wait()
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	// A token the controller does not know gets a 401. The gateway keeps it
	// and tries again later: the controller may have lost its database.
	gw, err := h.store.GatewayByToken(r.Context(), auth.HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown gateway token", http.StatusUnauthorized)
		return
	}
	if err != nil {
		log.Printf("hub: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("hub: gateway %s: %v", gw.ID, err)
		return
	}
	conn.SetReadLimit(protocol.MaxMessageSize)
	// Only a revocation sent over an authenticated connection revokes the
	// gateway: an offline gateway learns it when it connects again.
	if gw.Revoked {
		log.Printf("hub: gateway %s is revoked; telling it", gw.ID)
		revoke(conn)
		return
	}
	g := &gateway{id: gw.ID, siteID: gw.SiteID, conn: conn, tickets: make(chan struct{}, 1), config: make(chan struct{}, 1)}
	h.add(g)
	defer h.remove(g)
	err = h.serve(context.Background(), g)
	log.Printf("hub: gateway %s disconnected: %v", g.id, err)
}

// add registers g as the gateway's connection, closing the one it replaces.
// It runs before hello, so that Revoke, which runs after the database update,
// always finds a connection that got past the token check.
func (h *Hub) add(g *gateway) {
	h.mu.Lock()
	old := h.conns[g.id]
	h.conns[g.id] = g
	h.mu.Unlock()
	if old != nil {
		log.Printf("hub: gateway %s connected again; closing its previous connection", g.id)
		go old.conn.Close(protocol.CloseReplaced, "replaced by a new connection")
	}
}

func (h *Hub) remove(g *gateway) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[g.id] == g {
		delete(h.conns, g.id)
	}
}

// ticketSync is where a gateway's tickets.sync stands.
type ticketSync struct {
	acked int64 // rev the gateway has
	sent  int64 // to_rev of the page awaiting its ack, 0 if none
	// The tickets up to firstUpTo, the site's rev when a gateway with no
	// tickets said hello, are left out if they are finished: the gateway does
	// not have them, and they never change again (section 4.8). A ticket that
	// changes later gets a new rev above firstUpTo.
	firstUpTo int64
}

type received struct {
	msg protocol.Message
	err error
}

func (h *Hub) serve(ctx context.Context, g *gateway) error {
	id, conn := g.id, g.conn
	msg, err := read(ctx, conn, helloTimeout)
	if err != nil {
		return err
	}
	hello, ok := msg.(protocol.Hello)
	if !ok {
		send(ctx, conn, protocol.Error{Code: protocol.ErrorBadMessage, Message: "the first message must be hello", About: msg.Type()})
		conn.Close(websocket.StatusPolicyViolation, "expected hello")
		return fmt.Errorf("first message %s instead of hello", msg.Type())
	}
	if hello.Protocol != protocol.Version {
		send(ctx, conn, protocol.Error{Code: protocol.ErrorUnsupportedProtocol,
			Message: fmt.Sprintf("protocol %d is not supported, only %d", hello.Protocol, protocol.Version), About: protocol.TypeHello})
		conn.Close(protocol.CloseUnsupportedProtocol, "unsupported protocol")
		return fmt.Errorf("unsupported protocol %d", hello.Protocol)
	}
	now := h.now()
	info, err := h.store.GatewayHello(ctx, id, hello.Version, hello.Time.Sub(now).Milliseconds(), now, hello.TicketsRev)
	if errors.Is(err, store.ErrNotFound) {
		revoke(conn) // between the token check and now
		return errors.New("revoked")
	}
	if err != nil {
		conn.Close(websocket.StatusInternalError, "internal error")
		return err
	}
	if err := send(ctx, conn, protocol.Welcome{GatewayID: id, ServerTime: now, HeartbeatS: heartbeatS, LastEventSeq: info.LastEventSeq}); err != nil {
		return err
	}
	log.Printf("hub: gateway %s connected (version %s, clock %v off, tickets rev %d of %d)",
		id, hello.Version, hello.Time.Sub(now).Round(time.Second), hello.TicketsRev, info.SiteTicketsRev)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	msgs := make(chan received)
	go func() {
		for {
			msg, err := read(ctx, conn, h.silence)
			select {
			case msgs <- received{msg, err}:
			case <-ctx.Done():
				return
			}
			var bad badMessage
			if err != nil && !errors.As(err, &bad) {
				return
			}
		}
	}()

	// The rev of the config the gateway has, or was last sent.
	configSent := hello.ConfigRev
	if err := h.sendConfig(ctx, g, &configSent); err != nil {
		return err
	}
	sync := ticketSync{acked: hello.TicketsRev}
	if hello.TicketsRev == 0 {
		sync.firstUpTo = info.SiteTicketsRev
	}
	if err := h.sendTickets(ctx, g, &sync); err != nil {
		return err
	}
	// The gateway's last event stored, and the last one acked.
	stored, acked := info.LastEventSeq, info.LastEventSeq
	ackEvents := func() error {
		if stored == acked {
			return nil
		}
		acked = stored
		return send(ctx, conn, protocol.EventsAck{Upto: stored})
	}
	acks := time.NewTicker(h.ackEvery)
	defer acks.Stop()
	for {
		var r received
		select {
		case <-acks.C:
			if err := ackEvents(); err != nil {
				return err
			}
			continue
		case <-g.config:
			if err := h.sendConfig(ctx, g, &configSent); err != nil {
				return err
			}
			continue
		case <-g.tickets:
			if sync.sent == 0 {
				if err := h.sendTickets(ctx, g, &sync); err != nil {
					return err
				}
			}
			continue
		case r = <-msgs:
		}
		var bad badMessage
		if errors.As(r.err, &bad) {
			if err := send(ctx, conn, bad.reply); err != nil {
				return err
			}
			continue
		}
		if r.err != nil {
			return r.err
		}
		switch m := r.msg.(type) {
		case protocol.Heartbeat:
			data, _ := json.Marshal(m)
			now := h.now()
			if err := h.store.GatewayHeartbeat(ctx, id, data, m.Time.Sub(now).Milliseconds(), now); err != nil {
				log.Printf("hub: gateway %s: heartbeat: %v", id, err)
			}
			if err := send(ctx, conn, protocol.HeartbeatAck{ServerTime: now}); err != nil {
				return err
			}
		case protocol.TicketsAck:
			if sync.sent == 0 || m.Rev != sync.sent {
				log.Printf("hub: gateway %s: tickets.ack of rev %d ignored, expected %d", id, m.Rev, sync.sent)
				continue
			}
			if err := h.store.GatewayTicketsAck(ctx, id, m.Rev); err != nil {
				return err
			}
			sync.acked, sync.sent = m.Rev, 0
			if err := h.sendTickets(ctx, g, &sync); err != nil {
				return err
			}
		case protocol.ConfigAck:
			if err := h.store.GatewayConfigAck(ctx, id, m); err != nil {
				return err
			}
			if m.OK {
				log.Printf("hub: gateway %s applied config rev %d", id, m.Rev)
			} else {
				log.Printf("hub: gateway %s refused config rev %d: %s", id, m.Rev, m.Error)
			}
		case protocol.SessionReport:
			a, err := h.store.ApplySessionReport(ctx, id, m, h.now())
			if err != nil {
				return fmt.Errorf("event %d: %w", m.Seq, err)
			}
			stored = a.LastEventSeq
			if a.TicketsChanged != "" {
				h.TicketsChanged(a.TicketsChanged)
			}
			if stored-acked >= eventsAckBatch {
				if err := ackEvents(); err != nil {
					return err
				}
			}
		case protocol.UsageReport:
			changed, err := h.store.ApplyUsageReport(ctx, id, m, h.now())
			if err != nil {
				return fmt.Errorf("usage.report: %w", err)
			}
			if changed != "" {
				h.TicketsChanged(changed)
			}
		case protocol.Error:
			log.Printf("hub: gateway %s reports %s about %s: %s", id, m.Code, m.About, m.Message)
		default:
			log.Printf("hub: gateway %s: %s ignored", id, r.msg.Type())
		}
	}
}

// sendConfig sends the site's config if its rev is not the one the gateway
// has, or was last sent: a config.push is a complete state, so a gateway
// whose rev is ahead, after a database restore, gets it too.
func (h *Hub) sendConfig(ctx context.Context, g *gateway, sent *int64) error {
	c, err := h.store.SiteConfig(ctx, g.siteID)
	if err != nil {
		return fmt.Errorf("config of site %s: %w", g.siteID, err)
	}
	if c.Rev == *sent {
		return nil
	}
	if err := send(ctx, g.conn, c); err != nil {
		return err
	}
	*sent = c.Rev
	log.Printf("hub: gateway %s: config.push of rev %d", g.id, c.Rev)
	return nil
}

// sendTickets sends the next page of the site's tickets the gateway lacks,
// if there is one. The gateway gets the following page once it acks it.
func (h *Hub) sendTickets(ctx context.Context, g *gateway, sync *ticketSync) error {
	page, err := h.store.TicketsPage(ctx, g.siteID, g.id, sync.acked, h.pageSize+1)
	if err != nil {
		return fmt.Errorf("tickets of site %s after rev %d: %w", g.siteID, sync.acked, err)
	}
	if len(page) == 0 {
		return nil
	}
	more := len(page) > h.pageSize
	if more {
		page = page[:h.pageSize]
	}
	msg := protocol.TicketsSync{FromRev: sync.acked, ToRev: page[len(page)-1].Rev, More: more, Tickets: make([]protocol.Ticket, 0, len(page))}
	now := h.now()
	for _, t := range page {
		if t.Rev <= sync.firstUpTo && t.State.Finished(now) {
			continue
		}
		msg.Tickets = append(msg.Tickets, t.Ticket)
	}
	if err := send(ctx, g.conn, msg); err != nil {
		return err
	}
	sync.sent = msg.ToRev
	log.Printf("hub: gateway %s: tickets.sync of revs %d to %d, %d tickets", g.id, msg.FromRev, msg.ToRev, len(msg.Tickets))
	return nil
}

// badMessage is a message Decode refused; the connection stays open.
type badMessage struct {
	reply protocol.Error
}

func (b badMessage) Error() string { return b.reply.Message }

// read waits up to timeout for the next message. A timeout closes the
// connection.
func read(ctx context.Context, conn *websocket.Conn, timeout time.Duration) (protocol.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	msg, err := protocol.Decode(data)
	if err != nil {
		return nil, badMessage{protocol.ErrorReply(data, err)}
	}
	return msg, nil
}

func send(ctx context.Context, conn *websocket.Conn, msg protocol.Message) error {
	b, err := protocol.Encode(msg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}

func revoke(conn *websocket.Conn) {
	send(context.Background(), conn, protocol.Error{Code: protocol.ErrorRevoked, Message: "gateway revoked"})
	conn.Close(protocol.CloseRevoked, "gateway revoked")
}
