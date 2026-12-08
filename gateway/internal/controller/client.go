package controller

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"netaccess/gateway/internal/store"
	"netaccess/protocol"
)

var (
	errRevoked             = errors.New("the controller revoked this gateway")
	errUnsupportedProtocol = errors.New("the controller does not support this gateway's protocol version")
	// A 401 is not a revocation: a controller restored from an old backup,
	// or whose database was lost, does not know the token either.
	errTokenRejected = errors.New("the controller does not know this gateway's token (HTTP 401); it may have lost its database")
)

const (
	dialTimeout = 10 * time.Second
	// The controller answers welcome and heartbeat.ack within replyTimeout, or
	// the connection is dead.
	replyTimeout = 10 * time.Second
	// A connection that lasted stableAfter resets the reconnection backoff.
	stableAfter = time.Minute
	// After a 401, or a protocol the controller does not support, the
	// gateway tries again after slowRetry.
	slowRetry = time.Hour
	// The gateway looks for new outbox events every outboxEvery, and sends
	// them while fewer than outboxWindow sent events wait for their ack.
	outboxEvery  = time.Second
	outboxWindow = 1000
	// A usage.report goes every usageEvery (section 3.3).
	usageEvery = time.Minute
)

// Outbox holds the gateway's session reports until the controller stores
// them (section 3.5). *store.Store implements it.
type Outbox interface {
	ResumeOutbox(lastEventSeq int64) error
	Outbox(after int64, limit int) ([]protocol.SessionReport, error)
	AckOutbox(upto int64) error
}

// Client keeps the gateway connected to its controller.
type Client struct {
	id      store.Identity
	version string
	tls     *tls.Config
	now     func() time.Time
	// state returns the gateway's state for heartbeats, without the time.
	state func() protocol.Heartbeat
	// revoked records that the controller revoked the gateway.
	revoked func() error
	// tickets stores the tickets of a tickets.sync, and the rev they bring
	// the gateway to.
	tickets func(protocol.TicketsSync) error
	// config applies a config.push, or says why it cannot.
	config func(protocol.ConfigPush) error
	outbox Outbox
	// usage returns the totals of the active sessions.
	usage        func() ([]protocol.SessionUsage, error)
	replyTimeout time.Duration
	slowRetry    time.Duration
	outboxEvery  time.Duration
	usageEvery   time.Duration
}

// NewClient returns a client for the identity of an adopted gateway. now is
// the gateway's clock, which only goes into messages: with a pin, connecting
// does not depend on it.
func NewClient(id store.Identity, version string, now func() time.Time, state func() protocol.Heartbeat,
	revoked func() error, tickets func(protocol.TicketsSync) error, config func(protocol.ConfigPush) error, outbox Outbox,
	usage func() ([]protocol.SessionUsage, error)) *Client {
	return &Client{id: id, version: version, tls: TLSConfig(id.Pin, now), now: now, state: state,
		revoked: revoked, tickets: tickets, config: config, outbox: outbox, usage: usage,
		replyTimeout: replyTimeout, slowRetry: slowRetry, outboxEvery: outboxEvery, usageEvery: usageEvery}
}

// Run connects to the controller, and connects again whenever the
// connection ends, until ctx is done or the controller revokes the gateway.
// Only a revocation the controller sends over an authenticated connection
// (close code 4001, or an error "revoked") stops it.
func (c *Client) Run(ctx context.Context) {
	failures := 0
	for {
		connected, err := c.connect(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errRevoked) {
			log.Printf("controller: %v; new logins are refused until the gateway adopts a controller again", err)
			if err := c.revoked(); err != nil {
				log.Printf("controller: recording the revocation: %v", err)
			}
			return
		}
		var wait time.Duration
		switch {
		case errors.Is(err, errTokenRejected):
			log.Print("controller: warning: the gateway keeps its token and tickets, and logins go on")
			wait = c.slowRetry
		case errors.Is(err, errUnsupportedProtocol):
			wait = c.slowRetry
		default:
			if connected >= stableAfter {
				failures = 0
			} else {
				failures++
			}
			wait = backoff(failures)
		}
		log.Printf("controller: %v; connecting again in %v", err, wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// backoff returns a random wait of up to 2ⁿ seconds and at most a minute
// ("full jitter"), so gateways do not all reconnect at once.
func backoff(n int) time.Duration {
	limit := time.Minute
	if n < 6 {
		limit = time.Duration(1<<n) * time.Second
	}
	return rand.N(limit)
}

// connect runs one connection and returns how long it was open.
func (c *Client) connect(ctx context.Context) (time.Duration, error) {
	conn, resp, err := websocket.Dial(ctx, c.id.ControllerURL, &websocket.DialOptions{
		HTTPClient: &http.Client{Timeout: dialTimeout, Transport: &http.Transport{TLSClientConfig: c.tls}},
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.id.Token}},
	})
	if resp != nil && resp.StatusCode == http.StatusUnauthorized {
		return 0, errTokenRejected
	}
	if err != nil {
		return 0, err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(protocol.MaxMessageSize)
	start := time.Now()
	err = c.session(ctx, conn)
	return time.Since(start), err
}

func (c *Client) session(ctx context.Context, conn *websocket.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	state := c.state()
	if err := send(ctx, conn, protocol.Hello{Protocol: protocol.Version, Version: c.version, Time: c.now(),
		UptimeS: state.UptimeS, ConfigRev: c.id.ConfigRev, TicketsRev: c.id.TicketsRev}); err != nil {
		return err
	}
	msgs := make(chan protocol.Message)
	errc := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				errc <- err
				return
			}
			msg, err := protocol.Decode(data)
			if err != nil {
				send(ctx, conn, protocol.ErrorReply(data, err))
				continue
			}
			select {
			case msgs <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	var heartbeats, outboxTicks, usageTicks <-chan time.Time
	// The reply the gateway waits for: welcome, then each heartbeat.ack.
	waiting := time.After(c.replyTimeout)
	// The last outbox event sent, and the last one the controller stored.
	var sent, acked int64
	// After the welcome, a usage.report goes as soon as the outbox is empty,
	// once the controller has the sessions' starts (section 3.2).
	var usageDue bool
	usageIfDrained := func() error {
		if !usageDue || sent != acked {
			return nil
		}
		usageDue = false
		return c.sendUsage(ctx, conn)
	}
	for {
		select {
		case <-ctx.Done():
			conn.Close(websocket.StatusGoingAway, "gateway shutting down")
			return ctx.Err()
		case err := <-errc:
			return closeError(err)
		case <-waiting:
			return fmt.Errorf("no answer from the controller within %v", c.replyTimeout)
		case <-heartbeats:
			if err := c.heartbeat(ctx, conn); err != nil {
				return err
			}
			if waiting == nil {
				waiting = time.After(c.replyTimeout)
			}
		case <-outboxTicks:
			if err := c.sendOutbox(ctx, conn, &sent, acked); err != nil {
				return err
			}
		case <-usageTicks:
			if err := c.sendUsage(ctx, conn); err != nil {
				return err
			}
		case msg := <-msgs:
			switch m := msg.(type) {
			case protocol.Welcome:
				log.Printf("controller: connected to %s as gateway %s", c.id.ControllerURL, m.GatewayID)
				interval := time.Duration(m.HeartbeatS) * time.Second
				if interval <= 0 {
					interval = 30 * time.Second
				}
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				heartbeats = ticker.C
				// The first heartbeat gives the dashboard the gateway's state at once.
				if err := c.heartbeat(ctx, conn); err != nil {
					return err
				}
				waiting = time.After(c.replyTimeout)
				// The outbox goes on from the last event the controller stored.
				if err := c.outbox.ResumeOutbox(m.LastEventSeq); err != nil {
					return fmt.Errorf("outbox: %w", err)
				}
				sent, acked = m.LastEventSeq, m.LastEventSeq
				if err := c.sendOutbox(ctx, conn, &sent, acked); err != nil {
					return err
				}
				usageDue = true
				if err := usageIfDrained(); err != nil {
					return err
				}
				outboxTicker := time.NewTicker(c.outboxEvery)
				defer outboxTicker.Stop()
				outboxTicks = outboxTicker.C
				usageTicker := time.NewTicker(c.usageEvery)
				defer usageTicker.Stop()
				usageTicks = usageTicker.C
			case protocol.HeartbeatAck:
				waiting = nil
			case protocol.ConfigPush:
				// A config the gateway cannot apply gets ok false; it keeps
				// the previous one, and the connection goes on.
				ack := protocol.ConfigAck{Rev: m.Rev, OK: true}
				if err := c.config(m); err != nil {
					ack.OK, ack.Error = false, err.Error()
					log.Printf("controller: config rev %d refused: %v", m.Rev, err)
				} else {
					c.id.ConfigRev = m.Rev
					log.Printf("controller: config rev %d applied", m.Rev)
				}
				if err := send(ctx, conn, ack); err != nil {
					return err
				}
			case protocol.TicketsSync:
				if err := c.tickets(m); err != nil {
					return fmt.Errorf("storing the tickets of revs %d to %d: %w", m.FromRev, m.ToRev, err)
				}
				c.id.TicketsRev = m.ToRev
				log.Printf("controller: %d tickets stored, revs %d to %d", len(m.Tickets), m.FromRev, m.ToRev)
				if err := send(ctx, conn, protocol.TicketsAck{Rev: m.ToRev}); err != nil {
					return err
				}
			case protocol.EventsAck:
				if err := c.outbox.AckOutbox(m.Upto); err != nil {
					return fmt.Errorf("outbox: %w", err)
				}
				acked = max(acked, m.Upto)
				if err := c.sendOutbox(ctx, conn, &sent, acked); err != nil {
					return err
				}
				if err := usageIfDrained(); err != nil {
					return err
				}
			case protocol.Error:
				if m.Code == protocol.ErrorRevoked {
					return fmt.Errorf("%w (error %q)", errRevoked, m.Message)
				}
				log.Printf("controller: error %s about %q: %s", m.Code, m.About, m.Message)
			default:
				log.Printf("controller: %s ignored", msg.Type())
			}
		}
	}
}

// sendOutbox sends the outbox events after *sent, in order, while fewer than
// outboxWindow sent events wait for their ack.
func (c *Client) sendOutbox(ctx context.Context, conn *websocket.Conn, sent *int64, acked int64) error {
	room := outboxWindow - int(*sent-acked)
	if room <= 0 {
		return nil
	}
	events, err := c.outbox.Outbox(*sent, room)
	if err != nil {
		return fmt.Errorf("outbox: %w", err)
	}
	for _, e := range events {
		if err := send(ctx, conn, e); err != nil {
			return err
		}
		*sent = e.Seq
	}
	return nil
}

// sendUsage sends the totals of the active sessions, if there are any.
func (c *Client) sendUsage(ctx context.Context, conn *websocket.Conn) error {
	sessions, err := c.usage()
	if err != nil {
		log.Printf("controller: usage of the sessions: %v", err)
		return nil
	}
	if len(sessions) == 0 {
		return nil
	}
	return send(ctx, conn, protocol.UsageReport{Time: c.now(), Sessions: sessions})
}

func (c *Client) heartbeat(ctx context.Context, conn *websocket.Conn) error {
	hb := c.state()
	hb.Time = c.now()
	return send(ctx, conn, hb)
}

// closeError explains why the controller closed the connection.
func closeError(err error) error {
	switch code := websocket.CloseStatus(err); code {
	case protocol.CloseRevoked:
		return fmt.Errorf("%w (close code %d)", errRevoked, code)
	case protocol.CloseUnsupportedProtocol:
		return fmt.Errorf("%w (close code %d)", errUnsupportedProtocol, code)
	case protocol.CloseReplaced:
		return fmt.Errorf("another connection with this gateway's token took this one's place: %w", err)
	}
	return err
}

func send(ctx context.Context, conn *websocket.Conn, msg protocol.Message) error {
	b, err := protocol.Encode(msg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, replyTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}
