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
	GatewayByToken(ctx context.Context, tokenHash []byte) (string, error)
	GatewayHello(ctx context.Context, id, version string, clockSkewMS int64, now time.Time) (int64, error)
	GatewayHeartbeat(ctx context.Context, id string, data []byte, now time.Time) error
}

const (
	helloTimeout = 10 * time.Second
	// heartbeatS is the heartbeat interval given to gateways in welcome.
	heartbeatS = 30
	// A gateway that sends nothing for silenceTimeout, three heartbeats, is
	// offline: its connection is closed.
	silenceTimeout = 90 * time.Second
	writeTimeout   = 10 * time.Second
)

type Hub struct {
	store   Store
	now     func() time.Time
	silence time.Duration

	mu    sync.Mutex
	conns map[string]*websocket.Conn // by gateway ID
}

func New(st Store) *Hub {
	return &Hub{store: st, now: time.Now, silence: silenceTimeout, conns: map[string]*websocket.Conn{}}
}

// Online reports whether the gateway is connected.
func (h *Hub) Online(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id] != nil
}

// Revoke tells a connected gateway that it was revoked and closes its
// connection. The gateway's token must already be gone from the database.
func (h *Hub) Revoke(id string) {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn != nil {
		go revoke(conn)
	}
}

// Shutdown closes every connection with "going away", so the gateways
// reconnect once the controller is back.
func (h *Hub) Shutdown() {
	h.mu.Lock()
	conns := slices.Collect(maps.Values(h.conns))
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, conn := range conns {
		wg.Go(func() { conn.Close(websocket.StatusGoingAway, "controller shutting down") })
	}
	wg.Wait()
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	id, err := h.store.GatewayByToken(r.Context(), auth.HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown or revoked gateway", http.StatusUnauthorized)
		return
	}
	if err != nil {
		log.Printf("hub: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("hub: gateway %s: %v", id, err)
		return
	}
	conn.SetReadLimit(protocol.MaxMessageSize)
	h.add(id, conn)
	defer h.remove(id, conn)
	err = h.serve(context.Background(), id, conn)
	log.Printf("hub: gateway %s disconnected: %v", id, err)
}

// add registers conn as the gateway's connection, closing the one it
// replaces. It runs before hello, so that Revoke, which runs after the
// database update, always finds a connection that got past the token check.
func (h *Hub) add(id string, conn *websocket.Conn) {
	h.mu.Lock()
	old := h.conns[id]
	h.conns[id] = conn
	h.mu.Unlock()
	if old != nil {
		log.Printf("hub: gateway %s connected again; closing its previous connection", id)
		go old.Close(protocol.CloseReplaced, "replaced by a new connection")
	}
}

func (h *Hub) remove(id string, conn *websocket.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[id] == conn {
		delete(h.conns, id)
	}
}

func (h *Hub) serve(ctx context.Context, id string, conn *websocket.Conn) error {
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
	lastEventSeq, err := h.store.GatewayHello(ctx, id, hello.Version, hello.Time.Sub(now).Milliseconds(), now)
	if errors.Is(err, store.ErrNotFound) {
		revoke(conn) // between the token check and now
		return errors.New("revoked")
	}
	if err != nil {
		conn.Close(websocket.StatusInternalError, "internal error")
		return err
	}
	if err := send(ctx, conn, protocol.Welcome{GatewayID: id, ServerTime: now, HeartbeatS: heartbeatS, LastEventSeq: lastEventSeq}); err != nil {
		return err
	}
	log.Printf("hub: gateway %s connected (version %s, clock %v off)", id, hello.Version, hello.Time.Sub(now).Round(time.Second))

	for {
		msg, err := read(ctx, conn, h.silence)
		var bad badMessage
		if errors.As(err, &bad) {
			if err := send(ctx, conn, bad.reply); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		switch m := msg.(type) {
		case protocol.Heartbeat:
			data, _ := json.Marshal(m)
			now := h.now()
			if err := h.store.GatewayHeartbeat(ctx, id, data, now); err != nil {
				log.Printf("hub: gateway %s: heartbeat: %v", id, err)
			}
			if err := send(ctx, conn, protocol.HeartbeatAck{ServerTime: now}); err != nil {
				return err
			}
		case protocol.Error:
			log.Printf("hub: gateway %s reports %s about %s: %s", id, m.Code, m.About, m.Message)
		default:
			log.Printf("hub: gateway %s: %s ignored", id, msg.Type())
		}
	}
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
