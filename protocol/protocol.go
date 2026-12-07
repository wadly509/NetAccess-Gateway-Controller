// Package protocol defines the messages the gateway and the controller
// exchange over their WebSocket (docs/controller-konsepsyon.md, section 3).
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Version is the protocol version a gateway sends in hello.
const Version = 1

// MaxMessageSize is the largest message either side accepts.
const MaxMessageSize = 1 << 20

// WebSocket close codes.
const (
	CloseRevoked             = 4001 // the gateway was revoked
	CloseUnsupportedProtocol = 4002 // the controller does not support the gateway's protocol version
	CloseReplaced            = 4003 // another connection with the same token took this one's place
)

// Codes of the error message.
const (
	ErrorRevoked             = "revoked"
	ErrorUnknownType         = "unknown_type"
	ErrorBadMessage          = "bad_message"
	ErrorUnsupportedProtocol = "unsupported_protocol"
)

// Time modes of plans and tickets (section 4.6).
const (
	TimeModeContinuous = "continuous" // time runs from the first login
	TimeModeUsage      = "usage"      // time counts only while a session is active
)

// Session events, and why sessions end.
const (
	EventStart = "start"
	EventEnd   = "end"

	EndExpired  = "expired"
	EndQuota    = "quota"
	EndReplaced = "replaced"
	EndRevoked  = "revoked"
	EndPaused   = "paused" // the client pressed Pause on the portal
	EndIdle     = "idle"   // no traffic for idle_pause_minutes
)

// Message types.
const (
	TypeHello         = "hello"
	TypeWelcome       = "welcome"
	TypeHeartbeat     = "heartbeat"
	TypeHeartbeatAck  = "heartbeat.ack"
	TypeConfigPush    = "config.push"
	TypeConfigAck     = "config.ack"
	TypeTicketsSync   = "tickets.sync"
	TypeTicketsAck    = "tickets.ack"
	TypeSessionReport = "session.report"
	TypeUsageReport   = "usage.report"
	TypeEventsAck     = "events.ack"
	TypeError         = "error"
)

// Message is one of the message types of this package.
type Message interface {
	Type() string
}

// Hello is the gateway's first message on a new connection.
type Hello struct {
	Protocol   int       `json:"protocol"`
	Version    string    `json:"version"` // gateway software version
	Time       time.Time `json:"time"`    // gateway clock
	UptimeS    int64     `json:"uptime_s"`
	ConfigRev  int64     `json:"config_rev"`  // last config applied, 0 if none
	TicketsRev int64     `json:"tickets_rev"` // last tickets stored, 0 if none
}

// Welcome answers Hello.
type Welcome struct {
	GatewayID    string    `json:"gateway_id"`
	ServerTime   time.Time `json:"server_time"`
	HeartbeatS   int       `json:"heartbeat_s"`
	LastEventSeq int64     `json:"last_event_seq"` // last outbox event the controller stored
}

// Heartbeat keeps the connection alive and reports the gateway's state.
type Heartbeat struct {
	Time           time.Time `json:"time"`
	UptimeS        int64     `json:"uptime_s"`
	ActiveSessions int       `json:"active_sessions"`
	Load1          float64   `json:"load1"`
	MemFreeMB      int64     `json:"mem_free_mb"`
	DiskFreeMB     int64     `json:"disk_free_mb"`
	WANRxBytes     int64     `json:"wan_rx_bytes"`
	WANTxBytes     int64     `json:"wan_tx_bytes"`
}

// HeartbeatAck answers Heartbeat.
type HeartbeatAck struct {
	ServerTime time.Time `json:"server_time"`
}

// ConfigPush is the complete configuration the controller manages for a
// gateway's site. It replaces the previous one.
type ConfigPush struct {
	Rev            int64    `json:"rev"`
	SiteName       string   `json:"site_name"`
	WalledGarden   []string `json:"walled_garden"`
	BlockTethering bool     `json:"block_tethering"`
	Plans          []Plan   `json:"plans"`
}

// Plan is a kind of ticket on sale.
type Plan struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	TimeMode              string `json:"time_mode"`
	Minutes               int    `json:"minutes"`
	IdlePauseMinutes      int    `json:"idle_pause_minutes"`        // usage mode only, 0 means never
	IdleThresholdKBPerMin int    `json:"idle_threshold_kb_per_min"` // a minute with less traffic counts as idle
	DataMB                int    `json:"data_mb"`                   // 0 means unlimited
	DownKbps              int    `json:"down_kbps"`                 // 0 means unlimited
	UpKbps                int    `json:"up_kbps"`                   // 0 means unlimited
	PriceHTG              int    `json:"price_htg"`
}

// ConfigAck answers ConfigPush once the gateway applied it, or refused it.
type ConfigAck struct {
	Rev   int64  `json:"rev"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// TicketsSync carries the tickets of the site whose rev is in (FromRev, ToRev].
type TicketsSync struct {
	FromRev int64    `json:"from_rev"`
	ToRev   int64    `json:"to_rev"`
	More    bool     `json:"more"` // another page follows
	Tickets []Ticket `json:"tickets"`
}

// Ticket is a ticket as a gateway stores it. The fields after Revoked come
// from the other gateways of the site, and differ for each gateway.
type Ticket struct {
	Code                  string     `json:"code"`
	TimeMode              string     `json:"time_mode"`
	Minutes               int        `json:"minutes"`
	IdlePauseMinutes      int        `json:"idle_pause_minutes"`
	IdleThresholdKBPerMin int        `json:"idle_threshold_kb_per_min"`
	DataMB                int        `json:"data_mb"`
	DownKbps              int        `json:"down_kbps"`
	UpKbps                int        `json:"up_kbps"`
	ValidUntil            time.Time  `json:"valid_until"`
	Revoked               bool       `json:"revoked"`
	ActivatedAt           *time.Time `json:"activated_at"`      // first login on any gateway
	BytesElsewhere        int64      `json:"bytes_elsewhere"`   // data used on the other gateways
	SecondsElsewhere      int64      `json:"seconds_elsewhere"` // time counted on the other gateways
	ReplacedAt            *time.Time `json:"replaced_at"`       // latest login on another gateway
}

// TicketsAck answers TicketsSync once the gateway stored the tickets.
type TicketsAck struct {
	Rev int64 `json:"rev"`
}

// SessionReport tells the controller that a session started or ended. It
// goes through the gateway's outbox, so the controller may receive it again.
type SessionReport struct {
	Seq     int64   `json:"seq"`
	Event   string  `json:"event"`
	Session Session `json:"session"`
}

// Session is a device's use of a ticket on a gateway.
type Session struct {
	ID         string     `json:"id"` // random UUID made by the gateway
	TicketCode string     `json:"ticket_code"`
	MAC        string     `json:"mac"`
	IP         string     `json:"ip"`
	StartedAt  time.Time  `json:"started_at"` // gateway clock
	EndedAt    *time.Time `json:"ended_at"`
	EndReason  string     `json:"end_reason,omitempty"`
	Seconds    int64      `json:"seconds"` // connected time, on the gateway's monotonic clock
	BytesUp    int64      `json:"bytes_up"`
	BytesDown  int64      `json:"bytes_down"`
}

// UsageReport gives the totals of the active sessions. It is a snapshot: the
// next one replaces it, so it has no ack.
type UsageReport struct {
	Time     time.Time      `json:"time"`
	Sessions []SessionUsage `json:"sessions"`
}

// SessionUsage holds a session's totals since it started.
type SessionUsage struct {
	ID        string `json:"id"`
	Seconds   int64  `json:"seconds"`
	BytesUp   int64  `json:"bytes_up"`
	BytesDown int64  `json:"bytes_down"`
}

// EventsAck confirms every outbox event up to Upto.
type EventsAck struct {
	Upto int64 `json:"upto"`
}

// Error reports a problem with a message, or that the gateway is revoked.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	About   string `json:"about"` // type of the message the error is about
}

func (Hello) Type() string         { return TypeHello }
func (Welcome) Type() string       { return TypeWelcome }
func (Heartbeat) Type() string     { return TypeHeartbeat }
func (HeartbeatAck) Type() string  { return TypeHeartbeatAck }
func (ConfigPush) Type() string    { return TypeConfigPush }
func (ConfigAck) Type() string     { return TypeConfigAck }
func (TicketsSync) Type() string   { return TypeTicketsSync }
func (TicketsAck) Type() string    { return TypeTicketsAck }
func (SessionReport) Type() string { return TypeSessionReport }
func (UsageReport) Type() string   { return TypeUsageReport }
func (EventsAck) Type() string     { return TypeEventsAck }
func (Error) Type() string         { return TypeError }

var decoders = map[string]func(json.RawMessage) (Message, error){
	TypeHello:         decode[Hello],
	TypeWelcome:       decode[Welcome],
	TypeHeartbeat:     decode[Heartbeat],
	TypeHeartbeatAck:  decode[HeartbeatAck],
	TypeConfigPush:    decode[ConfigPush],
	TypeConfigAck:     decode[ConfigAck],
	TypeTicketsSync:   decode[TicketsSync],
	TypeTicketsAck:    decode[TicketsAck],
	TypeSessionReport: decode[SessionReport],
	TypeUsageReport:   decode[UsageReport],
	TypeEventsAck:     decode[EventsAck],
	TypeError:         decode[Error],
}

func decode[T Message](data json.RawMessage) (Message, error) {
	var msg T
	err := json.Unmarshal(data, &msg)
	return msg, err
}

// ErrUnknownType is returned by Decode for a message type it does not know.
// The receiver answers with an error message and keeps the connection open.
var ErrUnknownType = errors.New("unknown message type")

type envelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Encode returns msg in its envelope, ready to send.
func Encode(msg Message) ([]byte, error) {
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{Type: msg.Type(), Data: data})
}

// Decode parses a received message. Fields it does not know are ignored, so
// either side can add fields without breaking the other.
func Decode(b []byte) (Message, error) {
	var env envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	dec, ok := decoders[env.Type]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknownType, env.Type)
	}
	msg, err := dec(env.Data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", env.Type, err)
	}
	return msg, nil
}

// ErrorReply returns the error message that answers a received message
// Decode refused with err.
func ErrorReply(b []byte, err error) Error {
	var env envelope
	json.Unmarshal(b, &env)
	code := ErrorBadMessage
	if errors.Is(err, ErrUnknownType) {
		code = ErrorUnknownType
	}
	return Error{Code: code, Message: err.Error(), About: env.Type}
}
