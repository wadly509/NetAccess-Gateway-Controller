package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/store"
	"netaccess/protocol"
)

const (
	gatewayID = "0193a5c2-7d1e-7b3a-9f00-1c2d3e4f5a6b"
	token     = "gateway-token"
)

type fakeStore struct {
	mu        sync.Mutex
	revoked   bool
	skewMS    int64
	heartbeat []byte
}

func (f *fakeStore) GatewayByToken(_ context.Context, tokenHash []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked || string(tokenHash) != string(auth.HashToken(token)) {
		return "", store.ErrNotFound
	}
	return gatewayID, nil
}

func (f *fakeStore) GatewayHello(_ context.Context, id, version string, clockSkewMS int64, _ time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked {
		return 0, store.ErrNotFound
	}
	f.skewMS = clockSkewMS
	return 5120, nil
}

func (f *fakeStore) GatewayHeartbeat(_ context.Context, id string, data []byte, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heartbeat = data
	return nil
}

// newHub serves a hub whose clock is at now.
func newHub(t *testing.T, now time.Time) (*Hub, *fakeStore, *httptest.Server) {
	st := &fakeStore{}
	h := New(st)
	h.now = func() time.Time { return now }
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return h, st, srv
}

func dial(t *testing.T, srv *httptest.Server, tok string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}},
	})
}

func write(t *testing.T, conn *websocket.Conn, msg protocol.Message) {
	t.Helper()
	b, err := protocol.Encode(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

// receive returns the next message, or the error that ended the connection.
func receive(t *testing.T, conn *websocket.Conn) (protocol.Message, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	msg, err := protocol.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return msg, nil
}

// connect opens a connection with a gateway clock at gatewayTime, and
// returns it after welcome.
func connect(t *testing.T, srv *httptest.Server, gatewayTime time.Time) (*websocket.Conn, protocol.Welcome) {
	t.Helper()
	conn, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	write(t, conn, protocol.Hello{Protocol: protocol.Version, Version: "0.2.0", Time: gatewayTime})
	msg, err := receive(t, conn)
	if err != nil {
		t.Fatal(err)
	}
	welcome, ok := msg.(protocol.Welcome)
	if !ok {
		t.Fatalf("got %#v, want welcome", msg)
	}
	return conn, welcome
}

func wantClose(t *testing.T, conn *websocket.Conn, code websocket.StatusCode) {
	t.Helper()
	for {
		_, err := receive(t, conn)
		if err == nil {
			continue
		}
		if got := websocket.CloseStatus(err); got != code {
			t.Fatalf("connection ended with %v (status %d), want status %d", err, got, code)
		}
		return
	}
}

func TestSession(t *testing.T) {
	now := time.Date(2026, 12, 5, 14, 3, 0, 0, time.UTC)
	h, st, srv := newHub(t, now)
	// A gateway without a real-time clock can be a year behind.
	conn, welcome := connect(t, srv, now.AddDate(-1, 0, 0))
	if welcome.GatewayID != gatewayID || welcome.HeartbeatS != 30 || welcome.LastEventSeq != 5120 || !welcome.ServerTime.Equal(now) {
		t.Fatalf("welcome = %+v", welcome)
	}
	if want := -now.Sub(now.AddDate(-1, 0, 0)).Milliseconds(); st.skewMS != want {
		t.Fatalf("clock skew %d ms, want %d", st.skewMS, want)
	}
	if !h.Online(gatewayID) {
		t.Fatal("gateway not online after welcome")
	}

	conn.Write(context.Background(), websocket.MessageText, []byte(`{"type": "gateway.reboot", "data": {}}`))
	msg, err := receive(t, conn)
	if e, ok := msg.(protocol.Error); err != nil || !ok || e.Code != protocol.ErrorUnknownType || e.About != "gateway.reboot" {
		t.Fatalf("unknown type: got %#v, %v, want an unknown_type error", msg, err)
	}

	write(t, conn, protocol.Heartbeat{ActiveSessions: 14, MemFreeMB: 612})
	msg, err = receive(t, conn)
	if ack, ok := msg.(protocol.HeartbeatAck); err != nil || !ok || !ack.ServerTime.Equal(now) {
		t.Fatalf("heartbeat: got %#v, %v, want heartbeat.ack", msg, err)
	}
	var stored protocol.Heartbeat
	if err := json.Unmarshal(st.heartbeat, &stored); err != nil || stored.ActiveSessions != 14 || stored.MemFreeMB != 612 {
		t.Fatalf("stored heartbeat %s, %v", st.heartbeat, err)
	}
}

func TestUnknownToken(t *testing.T) {
	_, _, srv := newHub(t, time.Now())
	for _, tok := range []string{"", "made-up"} {
		_, resp, err := dial(t, srv, tok)
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: %v, want 401", tok, err)
		}
	}
}

func TestUnsupportedProtocol(t *testing.T) {
	h, _, srv := newHub(t, time.Now())
	conn, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	write(t, conn, protocol.Hello{Protocol: protocol.Version + 1})
	msg, err := receive(t, conn)
	if e, ok := msg.(protocol.Error); err != nil || !ok || e.Code != protocol.ErrorUnsupportedProtocol {
		t.Fatalf("got %#v, %v, want an unsupported_protocol error", msg, err)
	}
	wantClose(t, conn, protocol.CloseUnsupportedProtocol)
	waitOffline(t, h)
}

func TestReplaced(t *testing.T) {
	h, _, srv := newHub(t, time.Now())
	first, _ := connect(t, srv, time.Now())
	connect(t, srv, time.Now())
	wantClose(t, first, protocol.CloseReplaced)
	if !h.Online(gatewayID) {
		t.Fatal("the new connection is not online")
	}
}

func TestRevoke(t *testing.T) {
	h, st, srv := newHub(t, time.Now())
	conn, _ := connect(t, srv, time.Now())
	st.mu.Lock()
	st.revoked = true
	st.mu.Unlock()
	h.Revoke(gatewayID)
	msg, err := receive(t, conn)
	if e, ok := msg.(protocol.Error); err != nil || !ok || e.Code != protocol.ErrorRevoked {
		t.Fatalf("got %#v, %v, want a revoked error", msg, err)
	}
	wantClose(t, conn, protocol.CloseRevoked)
	waitOffline(t, h)
	if _, resp, err := dial(t, srv, token); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reconnecting after revoke: %v, want 401", err)
	}
}

func TestSilence(t *testing.T) {
	h, _, srv := newHub(t, time.Now())
	h.silence = 200 * time.Millisecond
	conn, _ := connect(t, srv, time.Now())
	if _, err := receive(t, conn); err == nil {
		t.Fatal("connection still open after the silence timeout")
	}
	waitOffline(t, h)
}

// The server's ReadTimeout limits API requests; it must not end a WebSocket.
// net/http clears the deadlines of a connection the WebSocket takes over.
func TestServerReadTimeout(t *testing.T) {
	st := &fakeStore{}
	h := New(st)
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	conn, _ := connect(t, srv, time.Now())
	time.Sleep(300 * time.Millisecond)
	write(t, conn, protocol.Heartbeat{})
	if msg, err := receive(t, conn); err != nil {
		t.Fatalf("after the server's ReadTimeout: %v", err)
	} else if _, ok := msg.(protocol.HeartbeatAck); !ok {
		t.Fatalf("got %#v, want heartbeat.ack", msg)
	}
}

func TestShutdown(t *testing.T) {
	h, _, srv := newHub(t, time.Now())
	conn, _ := connect(t, srv, time.Now())
	go h.Shutdown()
	wantClose(t, conn, websocket.StatusGoingAway)
}

func waitOffline(t *testing.T, h *Hub) {
	t.Helper()
	for range 100 {
		if !h.Online(gatewayID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("gateway still online")
}
