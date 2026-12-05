package controller

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"netaccess/gateway/internal/store"
	"netaccess/protocol"
)

// fakeController accepts gateways with the token "secret" and runs serve on
// each connection.
func fakeController(t *testing.T, serve func(conn *websocket.Conn)) (store.Identity, *atomic.Int32) {
	t.Helper()
	var connections atomic.Int32
	now := time.Now()
	cert := newCert(t, now.Add(-time.Hour), now.AddDate(10, 0, 0))
	srv := serveTLS(t, cert, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "unknown or revoked gateway", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		connections.Add(1)
		serve(conn)
	}))
	id := store.Identity{GatewayID: "g1", ControllerURL: "wss" + strings.TrimPrefix(srv.URL, "https") + "/v1/gateway/ws",
		Token: "secret", Pin: protocol.Pin(cert.Leaf), ConfigRev: 12, TicketsRev: 4031}
	return id, &connections
}

func newClient(id store.Identity, clock time.Time) (*Client, chan struct{}) {
	revoked := make(chan struct{})
	state := func() protocol.Heartbeat { return protocol.Heartbeat{UptimeS: 86400, ActiveSessions: 3} }
	c := NewClient(id, "0.2.0", func() time.Time { return clock }, state, func() error { close(revoked); return nil })
	return c, revoked
}

func receive(conn *websocket.Conn) (protocol.Message, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	return protocol.Decode(b)
}

func reply(conn *websocket.Conn, msg protocol.Message) {
	b, _ := protocol.Encode(msg)
	conn.Write(context.Background(), websocket.MessageText, b)
}

func TestHelloAndHeartbeats(t *testing.T) {
	clock := time.Date(2025, 12, 5, 14, 3, 0, 0, time.UTC) // a year behind
	got := make(chan protocol.Message, 10)
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		for {
			msg, err := receive(conn)
			if err != nil {
				return
			}
			got <- msg
			switch msg.(type) {
			case protocol.Hello:
				reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 1})
			case protocol.Heartbeat:
				reply(conn, protocol.HeartbeatAck{})
			}
		}
	})
	c, _ := newClient(id, clock)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	want := protocol.Hello{Protocol: protocol.Version, Version: "0.2.0", Time: clock, UptimeS: 86400, ConfigRev: 12, TicketsRev: 4031}
	if msg := <-got; msg != want {
		t.Fatalf("first message %#v, want %#v", msg, want)
	}
	// One heartbeat at once, then one per heartbeat_s.
	start := time.Now()
	for i := range 2 {
		select {
		case msg := <-got:
			if hb, ok := msg.(protocol.Heartbeat); !ok || hb.ActiveSessions != 3 || !hb.Time.Equal(clock) {
				t.Fatalf("message %d after welcome: %#v, want a heartbeat", i+1, msg)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("heartbeat %d did not come", i+1)
		}
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("second heartbeat after %v, want about 1 s", elapsed)
	}
}

func TestRevoked(t *testing.T) {
	// A connected gateway learns it from close code 4001.
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		receive(conn)
		reply(conn, protocol.Error{Code: protocol.ErrorRevoked, Message: "gateway revoked"})
		conn.Close(protocol.CloseRevoked, "gateway revoked")
	})
	c, revoked := newClient(id, time.Now())
	done := make(chan struct{})
	go func() { c.Run(context.Background()); close(done) }()
	for what, ch := range map[string]chan struct{}{"revocation recorded": revoked, "Run returned": done} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("close 4001: %s did not happen", what)
		}
	}

	// An offline gateway learns it from a 401 when it connects again.
	id, connections := fakeController(t, func(*websocket.Conn) {})
	id.Token = "revoked"
	c, revoked = newClient(id, time.Now())
	go c.Run(context.Background())
	select {
	case <-revoked:
	case <-time.After(5 * time.Second):
		t.Fatal("401: revocation not recorded")
	}
	if n := connections.Load(); n != 0 {
		t.Fatalf("%d connections accepted with a revoked token", n)
	}
}

func TestNoReply(t *testing.T) {
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		for {
			if _, err := receive(conn); err != nil {
				return
			}
		}
	})
	c, _ := newClient(id, time.Now())
	c.replyTimeout = 200 * time.Millisecond
	start := time.Now()
	_, err := c.connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no answer") || time.Since(start) > 2*time.Second {
		t.Fatalf("connect = %v after %v, want no answer after 200 ms", err, time.Since(start))
	}
}

func TestWrongPin(t *testing.T) {
	id, connections := fakeController(t, func(*websocket.Conn) {})
	other := newCert(t, time.Now(), time.Now().Add(time.Hour))
	id.Pin = protocol.Pin(other.Leaf)
	c, _ := newClient(id, time.Now())
	_, err := c.connect(context.Background())
	var pinErr *PinError
	if !errors.As(err, &pinErr) || connections.Load() != 0 {
		t.Fatalf("connect with a wrong pin = %v (%d connections), want a PinError", err, connections.Load())
	}
}

func TestBackoff(t *testing.T) {
	for n, limit := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 5: 32 * time.Second, 6: time.Minute, 30: time.Minute} {
		for range 100 {
			if d := backoff(n); d < 0 || d >= limit {
				t.Fatalf("backoff(%d) = %v, want [0, %v)", n, d, limit)
			}
		}
	}
}
