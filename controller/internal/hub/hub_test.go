package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	siteID    = "0193a5c2-0000-7000-8000-00000000000a"
	token     = "gateway-token"
)

type fakeStore struct {
	mu        sync.Mutex
	revoked   bool
	skewMS    int64
	heartbeat []byte
	tickets   []store.SyncTicket // of the site, by rev
	acks      []int64
	lastEvent int64                    // last outbox event stored
	events    []protocol.SessionReport // applied
	usage     []protocol.UsageReport
	// shared makes usage reports give the site's tickets a new rev.
	shared     bool
	config     protocol.ConfigPush // of the site
	configAcks []protocol.ConfigAck
}

func (f *fakeStore) SiteConfig(_ context.Context, site string) (protocol.ConfigPush, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.config, nil
}

func (f *fakeStore) GatewayConfigAck(_ context.Context, _ string, ack protocol.ConfigAck) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configAcks = append(f.configAcks, ack)
	return nil
}

func (f *fakeStore) ApplySessionReport(_ context.Context, _ string, r protocol.SessionReport, _ time.Time) (store.Applied, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Seq > f.lastEvent {
		f.events = append(f.events, r)
		f.lastEvent = r.Seq
	}
	return store.Applied{LastEventSeq: f.lastEvent}, nil
}

func (f *fakeStore) ApplyUsageReport(_ context.Context, _ string, r protocol.UsageReport, _ time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usage = append(f.usage, r)
	if f.shared {
		return siteID, nil
	}
	return "", nil
}

func (f *fakeStore) GatewayByToken(_ context.Context, tokenHash []byte) (store.GatewayAuth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if string(tokenHash) != string(auth.HashToken(token)) {
		return store.GatewayAuth{}, store.ErrNotFound
	}
	return store.GatewayAuth{ID: gatewayID, SiteID: siteID, Revoked: f.revoked}, nil
}

func (f *fakeStore) GatewayHello(_ context.Context, id, version string, clockSkewMS int64, _ time.Time, ticketsRev int64) (store.Hello, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked {
		return store.Hello{}, store.ErrNotFound
	}
	f.skewMS = clockSkewMS
	if f.lastEvent == 0 {
		f.lastEvent = 5120
	}
	h := store.Hello{LastEventSeq: f.lastEvent, SiteTicketsRev: ticketsRev}
	if n := len(f.tickets); n > 0 {
		h.SiteTicketsRev = max(h.SiteTicketsRev, f.tickets[n-1].Rev)
	}
	return h, nil
}

func (f *fakeStore) TicketsPage(_ context.Context, site, _ string, afterRev int64, limit int) ([]store.SyncTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var page []store.SyncTicket
	for _, t := range f.tickets {
		if site == siteID && t.Rev > afterRev && len(page) < limit {
			page = append(page, t)
		}
	}
	return page, nil
}

func (f *fakeStore) GatewayTicketsAck(_ context.Context, id string, rev int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acks = append(f.acks, rev)
	return nil
}

// addTicket gives the site a ticket under the next rev.
func (f *fakeStore) addTicket(code string, revoked bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tickets = append(f.tickets, store.SyncTicket{
		Rev:    int64(len(f.tickets) + 1),
		Ticket: protocol.Ticket{Code: code, Revoked: revoked},
		State:  protocol.TicketState{TimeMode: protocol.TimeModeContinuous, Minutes: 60, Revoked: revoked},
	})
}

func (f *fakeStore) GatewayHeartbeat(_ context.Context, id string, data []byte, clockSkewMS int64, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heartbeat, f.skewMS = data, clockSkewMS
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
	return connectRev(t, srv, gatewayTime, 0)
}

// connectRev is connect for a gateway that has the tickets up to ticketsRev.
func connectRev(t *testing.T, srv *httptest.Server, gatewayTime time.Time, ticketsRev int64) (*websocket.Conn, protocol.Welcome) {
	t.Helper()
	conn, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	write(t, conn, protocol.Hello{Protocol: protocol.Version, Version: "0.2.0", Time: gatewayTime, TicketsRev: ticketsRev})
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

	// NTP set the gateway's clock right: its heartbeats give the new skew.
	write(t, conn, protocol.Heartbeat{Time: now.Add(-2 * time.Second), ActiveSessions: 14, MemFreeMB: 612})
	msg, err = receive(t, conn)
	if ack, ok := msg.(protocol.HeartbeatAck); err != nil || !ok || !ack.ServerTime.Equal(now) {
		t.Fatalf("heartbeat: got %#v, %v, want heartbeat.ack", msg, err)
	}
	var stored protocol.Heartbeat
	if err := json.Unmarshal(st.heartbeat, &stored); err != nil || stored.ActiveSessions != 14 || stored.MemFreeMB != 612 {
		t.Fatalf("stored heartbeat %s, %v", st.heartbeat, err)
	}
	if st.skewMS != -2000 {
		t.Fatalf("clock skew %d ms after the heartbeat, want -2000", st.skewMS)
	}
}

// A gateway whose config_rev is not the site's gets a config.push after
// welcome, and another whenever the site's config changes; the hub records
// its acks.
func TestConfigPush(t *testing.T) {
	h, st, srv := newHub(t, time.Now())
	st.config = protocol.ConfigPush{Rev: 13, SiteName: "WiFi Delmas 33", WalledGarden: []string{"wikipedia.org"}, BlockTethering: true}
	conn, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	write(t, conn, protocol.Hello{Protocol: protocol.Version, Time: time.Now(), ConfigRev: 12})
	receive(t, conn) // welcome
	wantConfig := func(rev int64) {
		t.Helper()
		msg, err := receive(t, conn)
		if c, ok := msg.(protocol.ConfigPush); err != nil || !ok || c.Rev != rev || c.SiteName != "WiFi Delmas 33" {
			t.Fatalf("got %#v, %v, want config.push of rev %d", msg, err, rev)
		}
	}
	// heartbeat returns once the hub handled the messages before it.
	heartbeat := func() {
		t.Helper()
		write(t, conn, protocol.Heartbeat{Time: time.Now()})
		if msg, err := receive(t, conn); err != nil || msg.Type() != protocol.TypeHeartbeatAck {
			t.Fatalf("got %#v, %v, want heartbeat.ack", msg, err)
		}
	}
	wantConfig(13)
	write(t, conn, protocol.ConfigAck{Rev: 13, Error: `walled_garden: invalid domain "exa mple.org"`})
	heartbeat()

	st.mu.Lock()
	st.config.Rev = 14
	st.mu.Unlock()
	h.ConfigChanged(siteID)
	wantConfig(14)
	write(t, conn, protocol.ConfigAck{Rev: 14, OK: true})
	// The plans changed, but not this site's config_rev: nothing to send.
	h.PlansChanged()
	heartbeat()
	st.mu.Lock()
	acks := slices.Clone(st.configAcks)
	st.mu.Unlock()
	if !slices.Equal(acks, []protocol.ConfigAck{{Rev: 13, Error: `walled_garden: invalid domain "exa mple.org"`}, {Rev: 14, OK: true}}) {
		t.Fatalf("acks stored %+v", acks)
	}

	// A gateway that has the site's config gets none.
	conn2, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.CloseNow()
	write(t, conn2, protocol.Hello{Protocol: protocol.Version, Time: time.Now(), ConfigRev: 14})
	receive(t, conn2) // welcome
	write(t, conn2, protocol.Heartbeat{Time: time.Now()})
	if msg, err := receive(t, conn2); err != nil || msg.Type() != protocol.TypeHeartbeatAck {
		t.Fatalf("got %#v, %v, want heartbeat.ack and no config.push", msg, err)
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
	wantRevoked(t, conn)
	waitOffline(t, h)

	// A gateway offline when it was revoked learns it when it connects again,
	// over the connection its token opens: a 401 would not revoke it.
	conn, _, err := dial(t, srv, token)
	if err != nil {
		t.Fatalf("reconnecting after revoke: %v", err)
	}
	defer conn.CloseNow()
	wantRevoked(t, conn)
	if h.Online(gatewayID) {
		t.Fatal("a revoked gateway is online")
	}
}

func wantRevoked(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	msg, err := receive(t, conn)
	if e, ok := msg.(protocol.Error); err != nil || !ok || e.Code != protocol.ErrorRevoked {
		t.Fatalf("got %#v, %v, want a revoked error", msg, err)
	}
	wantClose(t, conn, protocol.CloseRevoked)
}

// wantSync waits for the next tickets.sync and checks its revs and codes.
func wantSync(t *testing.T, conn *websocket.Conn, from, to int64, more bool, codes ...string) {
	t.Helper()
	msg, err := receive(t, conn)
	sync, ok := msg.(protocol.TicketsSync)
	if err != nil || !ok {
		t.Fatalf("got %#v, %v, want tickets.sync", msg, err)
	}
	var got []string
	for _, tk := range sync.Tickets {
		got = append(got, tk.Code)
	}
	if sync.FromRev != from || sync.ToRev != to || sync.More != more || strings.Join(got, " ") != strings.Join(codes, " ") {
		t.Fatalf("tickets.sync %d to %d (more %v) with %v, want %d to %d (more %v) with %v",
			sync.FromRev, sync.ToRev, sync.More, got, from, to, more, codes)
	}
}

func TestTicketsSync(t *testing.T) {
	h, st, srv := newHub(t, time.Now())
	h.pageSize = 2
	st.addTicket("AAAAAAAA", false)
	st.addTicket("BBBBBBBB", true) // finished: a new gateway does not need it
	st.addTicket("CCCCCCCC", false)
	st.addTicket("DDDDDDDD", false)
	st.addTicket("EEEEEEEE", false)

	conn, _ := connect(t, srv, time.Now())
	wantSync(t, conn, 0, 2, true, "AAAAAAAA")
	// The next page comes after the ack, and the last one says there is no more.
	write(t, conn, protocol.TicketsAck{Rev: 2})
	wantSync(t, conn, 2, 4, true, "CCCCCCCC", "DDDDDDDD")
	write(t, conn, protocol.TicketsAck{Rev: 4})
	wantSync(t, conn, 4, 5, false, "EEEEEEEE")
	write(t, conn, protocol.TicketsAck{Rev: 5})

	// New tickets, and a ticket revoked after the hello, come when the site's
	// tickets change.
	st.addTicket("FFFFFFFF", false)
	st.addTicket("AAAAAAAA", true)
	h.TicketsChanged("another site")
	h.TicketsChanged(siteID)
	wantSync(t, conn, 5, 7, false, "FFFFFFFF", "AAAAAAAA")
	write(t, conn, protocol.TicketsAck{Rev: 7})
	write(t, conn, protocol.Heartbeat{})
	if msg, err := receive(t, conn); err != nil {
		t.Fatal(err)
	} else if _, ok := msg.(protocol.HeartbeatAck); !ok {
		t.Fatalf("got %#v after the last ack, want only heartbeat.ack", msg)
	}
	st.mu.Lock()
	acks := st.acks
	st.mu.Unlock()
	if !slices.Equal(acks, []int64{2, 4, 5, 7}) {
		t.Fatalf("acks stored %v", acks)
	}

	// A gateway with tickets already gets the finished ones too: it may have
	// them from before.
	conn.CloseNow()
	conn, _ = connectRev(t, srv, time.Now(), 1)
	wantSync(t, conn, 1, 3, true, "BBBBBBBB", "CCCCCCCC")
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

func event(seq int64) protocol.SessionReport {
	return protocol.SessionReport{Seq: seq, Event: protocol.EventStart, Session: protocol.Session{ID: fmt.Sprint(seq)}}
}

// wantAck waits for the next events.ack, answering nothing else.
func wantAck(t *testing.T, conn *websocket.Conn, upto int64) {
	t.Helper()
	msg, err := receive(t, conn)
	if ack, ok := msg.(protocol.EventsAck); err != nil || !ok || ack.Upto != upto {
		t.Fatalf("got %#v, %v, want events.ack up to %d", msg, err, upto)
	}
}

// The hub acks every 100 events, and an event it stored already changes
// nothing (section 3.5).
func TestEventsAckBatch(t *testing.T) {
	h, st, srv := newHub(t, time.Now())
	h.ackEvery = time.Hour
	conn, welcome := connect(t, srv, time.Now())
	if welcome.LastEventSeq != 5120 {
		t.Fatalf("welcome %+v, want last_event_seq 5120", welcome)
	}
	for seq := int64(5121); seq <= 5350; seq++ {
		write(t, conn, event(seq))
	}
	write(t, conn, event(5121)) // sent again
	wantAck(t, conn, 5220)
	wantAck(t, conn, 5320)
	write(t, conn, protocol.Heartbeat{})
	if msg, err := receive(t, conn); err != nil {
		t.Fatal(err)
	} else if _, ok := msg.(protocol.HeartbeatAck); !ok {
		t.Fatalf("got %#v, want heartbeat.ack and no other events.ack", msg)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.events) != 230 || st.lastEvent != 5350 {
		t.Fatalf("%d events applied up to %d, want 230 up to 5350", len(st.events), st.lastEvent)
	}
}

// Fewer than 100 events are acked within a second, and the gateway's
// welcome gives the last event stored.
func TestEventsAckTimer(t *testing.T) {
	h, _, srv := newHub(t, time.Now())
	h.ackEvery = 50 * time.Millisecond
	conn, _ := connect(t, srv, time.Now())
	for seq := int64(5121); seq <= 5123; seq++ {
		write(t, conn, event(seq))
	}
	wantAck(t, conn, 5123)
	conn.CloseNow()
	waitOffline(t, h)
	if _, welcome := connect(t, srv, time.Now()); welcome.LastEventSeq != 5123 {
		t.Fatalf("welcome after a reconnection %+v, want last_event_seq 5123", welcome)
	}
}

// A usage report that gives a shared ticket a new rev sends it to the
// site's gateways.
func TestUsageReport(t *testing.T) {
	_, st, srv := newHub(t, time.Now())
	conn, _ := connect(t, srv, time.Now())
	st.mu.Lock()
	st.shared = true
	st.mu.Unlock()
	st.addTicket("AAAAAAAA", false)
	report := protocol.UsageReport{Time: time.Now().UTC(), Sessions: []protocol.SessionUsage{{ID: "s1", Seconds: 60, BytesDown: 1 << 20}}}
	write(t, conn, report)
	wantSync(t, conn, 0, 1, false, "AAAAAAAA")
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.usage) != 1 || st.usage[0].Sessions[0] != report.Sessions[0] {
		t.Fatalf("usage reports %+v", st.usage)
	}
}
