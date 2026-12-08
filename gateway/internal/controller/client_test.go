package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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
	return fakeControllerFunc(t, func() bool { return true }, serve)
}

// fakeControllerFunc is fakeController, but it knows the token "secret" only
// while known returns true.
func fakeControllerFunc(t *testing.T, known func() bool, serve func(conn *websocket.Conn)) (store.Identity, *atomic.Int32) {
	t.Helper()
	var connections atomic.Int32
	now := time.Now()
	cert := newCert(t, now.Add(-time.Hour), now.AddDate(10, 0, 0))
	srv := serveTLS(t, cert, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || !known() {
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
	tickets := func(protocol.TicketsSync) error { return nil }
	usage := func() ([]protocol.SessionUsage, error) { return nil, nil }
	config := func(protocol.ConfigPush) error { return nil }
	c := NewClient(id, "0.2.0", func() time.Time { return clock }, state, func() error { close(revoked); return nil }, tickets,
		config, &fakeOutbox{}, usage)
	return c, revoked
}

// fakeOutbox holds session reports in memory.
type fakeOutbox struct {
	mu      sync.Mutex
	events  []protocol.SessionReport
	resumed []int64
	acks    []int64
}

func (o *fakeOutbox) add(seq int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, protocol.SessionReport{Seq: seq, Event: protocol.EventStart, Session: protocol.Session{ID: fmt.Sprint(seq)}})
}

func (o *fakeOutbox) drop(upto int64) {
	o.events = slices.DeleteFunc(o.events, func(e protocol.SessionReport) bool { return e.Seq <= upto })
}

func (o *fakeOutbox) ResumeOutbox(last int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumed = append(o.resumed, last)
	o.drop(last)
	return nil
}

func (o *fakeOutbox) Outbox(after int64, limit int) ([]protocol.SessionReport, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var events []protocol.SessionReport
	for _, e := range o.events {
		if e.Seq > after && len(events) < limit {
			events = append(events, e)
		}
	}
	return events, nil
}

func (o *fakeOutbox) AckOutbox(upto int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.acks = append(o.acks, upto)
	o.drop(upto)
	return nil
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

// A revocation comes over an authenticated connection: close code 4001, or
// an error "revoked" (section 2.3).
func TestRevoked(t *testing.T) {
	for name, serve := range map[string]func(conn *websocket.Conn){
		"close 4001": func(conn *websocket.Conn) {
			receive(conn)
			conn.Close(protocol.CloseRevoked, "gateway revoked")
		},
		"error revoked": func(conn *websocket.Conn) {
			receive(conn)
			reply(conn, protocol.Error{Code: protocol.ErrorRevoked, Message: "gateway revoked"})
			receive(conn) // the connection stays open until the gateway closes it
		},
	} {
		id, _ := fakeController(t, serve)
		c, revoked := newClient(id, time.Now())
		done := make(chan struct{})
		go func() { c.Run(context.Background()); close(done) }()
		for what, ch := range map[string]chan struct{}{"revocation recorded": revoked, "Run returned": done} {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: %s did not happen", name, what)
			}
		}
	}
}

// A 401 is not a revocation: the gateway keeps its token, tries again after
// slowRetry, and is back to normal once the controller knows it again.
func TestTokenRejected(t *testing.T) {
	var known atomic.Bool
	hello := make(chan struct{}, 1)
	id, connections := fakeControllerFunc(t, known.Load, func(conn *websocket.Conn) {
		receive(conn)
		hello <- struct{}{}
		reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 30})
		receive(conn)
	})
	c, revoked := newClient(id, time.Now())
	c.slowRetry = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	time.Sleep(100 * time.Millisecond)
	if n := connections.Load(); n != 0 {
		t.Fatalf("%d connections with an unknown token", n)
	}
	known.Store(true) // the controller's database is back
	select {
	case <-hello:
	case <-revoked:
		t.Fatal("a 401 revoked the gateway")
	case <-time.After(5 * time.Second):
		t.Fatal("the gateway did not connect again")
	}
	select {
	case <-revoked:
		t.Fatal("a 401 revoked the gateway")
	default:
	}
}

func TestTicketsSync(t *testing.T) {
	sync := protocol.TicketsSync{FromRev: 4031, ToRev: 5031, Tickets: []protocol.Ticket{{Code: "KLTCSWDC"}}}
	acks := make(chan protocol.Message, 1)
	hellos := make(chan protocol.Hello, 2)
	var n atomic.Int32
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		msg, _ := receive(conn)
		hellos <- msg.(protocol.Hello)
		reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 30})
		if n.Add(1) > 1 {
			receive(conn)
			return
		}
		reply(conn, sync)
		for {
			msg, err := receive(conn)
			if err != nil {
				return
			}
			if _, ok := msg.(protocol.TicketsAck); ok {
				acks <- msg
				conn.Close(websocket.StatusGoingAway, "restarting")
				return
			}
		}
	})
	stored := make(chan protocol.TicketsSync, 1)
	c, _ := newClient(id, time.Now())
	c.tickets = func(s protocol.TicketsSync) error { stored <- s; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	select {
	case ack := <-acks:
		if s := <-stored; ack != (protocol.TicketsAck{Rev: 5031}) || s.ToRev != 5031 || len(s.Tickets) != 1 {
			t.Fatalf("ack %#v after storing %+v", ack, s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no tickets.ack")
	}
	// After a reconnection, hello gives the new rev.
	<-hellos
	select {
	case h := <-hellos:
		if h.TicketsRev != 5031 {
			t.Fatalf("hello after the sync has tickets_rev %d, want 5031", h.TicketsRev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reconnection")
	}
}

// A config the gateway refuses gets ok false, and the connection goes on; the
// rev of the one it applies is in the next hello.
func TestConfigPush(t *testing.T) {
	acks := make(chan protocol.ConfigAck, 2)
	hellos := make(chan protocol.Hello, 2)
	var n atomic.Int32
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		msg, _ := receive(conn)
		hellos <- msg.(protocol.Hello)
		reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 30})
		if n.Add(1) > 1 {
			receive(conn)
			return
		}
		reply(conn, protocol.ConfigPush{Rev: 13, WalledGarden: []string{"exa mple.org"}})
		reply(conn, protocol.ConfigPush{Rev: 14, WalledGarden: []string{"pay.example.com"}})
		for got := 0; got < 2; {
			msg, err := receive(conn)
			if err != nil {
				return
			}
			if ack, ok := msg.(protocol.ConfigAck); ok {
				acks <- ack
				got++
			}
		}
		conn.Close(websocket.StatusGoingAway, "restarting")
	})
	c, _ := newClient(id, time.Now())
	var applied []int64
	c.config = func(p protocol.ConfigPush) error {
		if err := protocol.CheckConfig(p); err != nil {
			return err
		}
		applied = append(applied, p.Rev)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	for _, want := range []protocol.ConfigAck{
		{Rev: 13, Error: `walled_garden: invalid domain "exa mple.org"`},
		{Rev: 14, OK: true},
	} {
		select {
		case ack := <-acks:
			if ack != want {
				t.Fatalf("config.ack %+v, want %+v", ack, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no config.ack of rev %d", want.Rev)
		}
	}
	if h := <-hellos; h.ConfigRev != 12 {
		t.Fatalf("first hello has config_rev %d, want 12", h.ConfigRev)
	}
	select {
	case h := <-hellos:
		if h.ConfigRev != 14 || !slices.Equal(applied, []int64{14}) {
			t.Fatalf("hello after the configs has config_rev %d (applied %v), want 14", h.ConfigRev, applied)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reconnection")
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

// After welcome the gateway sends its outbox from the controller's
// last_event_seq, at most 1000 events ahead of the acks, and new events as
// they come; usage reports go on the side (section 3.5).
func TestOutbox(t *testing.T) {
	o := &fakeOutbox{}
	for seq := int64(1); seq <= 1500; seq++ {
		o.add(seq)
	}
	conns := make(chan *websocket.Conn)
	done := make(chan struct{})
	defer close(done)
	id, _ := fakeController(t, func(conn *websocket.Conn) {
		conns <- conn
		<-done
	})
	clock := time.Date(2026, 12, 5, 14, 3, 0, 0, time.UTC)
	c, _ := newClient(id, clock)
	c.outbox, c.outboxEvery, c.usageEvery = o, 20*time.Millisecond, 200*time.Millisecond
	totals := []protocol.SessionUsage{{ID: "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b", Seconds: 60, BytesUp: 1, BytesDown: 2}}
	c.usage = func() ([]protocol.SessionUsage, error) { return totals, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	conn := <-conns
	receive(conn) // hello
	reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 30, LastEventSeq: 2})

	// next returns the next session or usage report, answering heartbeats.
	next := func() protocol.Message {
		t.Helper()
		for {
			msg, err := receive(conn)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := msg.(protocol.Heartbeat); ok {
				reply(conn, protocol.HeartbeatAck{})
				continue
			}
			return msg
		}
	}
	// wantEvents reads the events from up to to, skipping usage reports.
	wantEvents := func(from, to int64) {
		t.Helper()
		for seq := from; seq <= to; {
			switch m := next().(type) {
			case protocol.UsageReport:
			case protocol.SessionReport:
				if m.Seq != seq {
					t.Fatalf("event %d, want %d", m.Seq, seq)
				}
				seq++
			default:
				t.Fatalf("got %#v, want event %d", m, seq)
			}
		}
	}
	wantEvents(3, 1002)
	// 1000 events wait for their ack: the next report is a usage report.
	msg := next()
	if u, ok := msg.(protocol.UsageReport); !ok || !u.Time.Equal(clock) || !slices.Equal(u.Sessions, totals) {
		t.Fatalf("got %#v after 1000 events, want a usage report and no event", msg)
	}
	reply(conn, protocol.EventsAck{Upto: 1002})
	wantEvents(1003, 1500)
	o.add(1501)
	wantEvents(1501, 1501)

	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.Equal(o.resumed, []int64{2}) || !slices.Equal(o.acks, []int64{1002}) || len(o.events) != 499 {
		t.Fatalf("outbox resumed at %v, acked %v, %d events left, want 2, 1002 and 499", o.resumed, o.acks, len(o.events))
	}
}

// After the welcome, a usage.report goes as soon as the controller acked the
// whole outbox, then every usageEvery (section 3.2).
func TestUsageAfterOutbox(t *testing.T) {
	for _, events := range []int64{0, 3} {
		o := &fakeOutbox{}
		for seq := int64(1); seq <= events; seq++ {
			o.add(seq)
		}
		conns := make(chan *websocket.Conn)
		done := make(chan struct{})
		id, _ := fakeController(t, func(conn *websocket.Conn) {
			conns <- conn
			<-done
		})
		c, _ := newClient(id, time.Now())
		c.outbox, c.outboxEvery, c.usageEvery = o, 20*time.Millisecond, time.Hour
		totals := []protocol.SessionUsage{{ID: "6f1c2e9a-4b7d-4e2f-9a31-0c5d8e7f6a1b", Seconds: 60}}
		c.usage = func() ([]protocol.SessionUsage, error) { return totals, nil }
		ctx, cancel := context.WithCancel(context.Background())
		go c.Run(ctx)
		conn := <-conns
		receive(conn) // hello
		reply(conn, protocol.Welcome{GatewayID: "g1", HeartbeatS: 30})
		if msg, err := receive(conn); err != nil || msg.Type() != protocol.TypeHeartbeat {
			t.Fatalf("got %#v, %v, want the first heartbeat", msg, err)
		}
		wantEvent := func(seq int64) {
			t.Helper()
			if msg, err := receive(conn); err != nil {
				t.Fatal(err)
			} else if r, ok := msg.(protocol.SessionReport); !ok || r.Seq != seq {
				t.Fatalf("got %#v, want event %d", msg, seq)
			}
		}
		for seq := int64(1); seq <= events; seq++ {
			wantEvent(seq)
		}
		if events > 0 {
			o.add(events + 1) // the outbox is not empty before the ack
			wantEvent(events + 1)
			reply(conn, protocol.EventsAck{Upto: events + 1})
		}
		if msg, err := receive(conn); err != nil {
			t.Fatal(err)
		} else if u, ok := msg.(protocol.UsageReport); !ok || !slices.Equal(u.Sessions, totals) {
			t.Fatalf("%d events: got %#v once the outbox was acked, want a usage report", events, msg)
		}
		// Not after each ack: the next one goes in an hour.
		o.add(events + 2)
		wantEvent(events + 2)
		reply(conn, protocol.EventsAck{Upto: events + 2})
		ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
		if _, data, err := conn.Read(ctx2); err == nil {
			t.Fatalf("%d events: got %s after a later ack, want nothing", events, data)
		}
		cancel2()
		cancel()
		close(done)
	}
}
