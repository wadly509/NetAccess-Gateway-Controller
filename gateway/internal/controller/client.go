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
)

const (
	dialTimeout = 10 * time.Second
	// The controller answers welcome and heartbeat.ack within replyTimeout, or
	// the connection is dead.
	replyTimeout = 10 * time.Second
	// A connection that lasted stableAfter resets the reconnection backoff.
	stableAfter = time.Minute
)

// Client keeps the gateway connected to its controller.
type Client struct {
	id      store.Identity
	version string
	tls     *tls.Config
	now     func() time.Time
	// state returns the gateway's state for heartbeats, without the time.
	state func() protocol.Heartbeat
	// revoked records that the controller revoked the gateway.
	revoked      func() error
	replyTimeout time.Duration
}

// NewClient returns a client for the identity of an adopted gateway. now is
// the gateway's clock, which only goes into messages: with a pin, connecting
// does not depend on it.
func NewClient(id store.Identity, version string, now func() time.Time, state func() protocol.Heartbeat, revoked func() error) *Client {
	return &Client{id: id, version: version, tls: TLSConfig(id.Pin, now), now: now, state: state, revoked: revoked, replyTimeout: replyTimeout}
}

// Run connects to the controller, and connects again whenever the
// connection ends, until ctx is done or the controller revokes the gateway.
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
		if errors.Is(err, errUnsupportedProtocol) {
			wait = time.Hour
		} else {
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
		return 0, fmt.Errorf("%w (HTTP 401)", errRevoked)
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

	var heartbeats <-chan time.Time
	// The reply the gateway waits for: welcome, then each heartbeat.ack.
	waiting := time.After(c.replyTimeout)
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
			case protocol.HeartbeatAck:
				waiting = nil
			case protocol.Error:
				log.Printf("controller: error %s about %q: %s", m.Code, m.About, m.Message)
			default:
				log.Printf("controller: %s ignored", msg.Type())
			}
		}
	}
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
