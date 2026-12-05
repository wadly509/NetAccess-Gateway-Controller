package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// docExamples returns the JSON examples of section 3.3 of the design
// document, which is the specification of the messages.
func docExamples(t *testing.T) []string {
	doc, err := os.ReadFile("../docs/controller-konsepsyon.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(doc), "\n### 3.3 ")
	section, _, _ = strings.Cut(section, "\n### 3.4 ")
	var examples []string
	for _, m := range regexp.MustCompile("(?s)```json\n(.*?)\n```").FindAllStringSubmatch(section, -1) {
		examples = append(examples, m[1])
	}
	return examples
}

// keyPaths lists every object key in a JSON document, as paths like
// ".data.tickets[].code".
func keyPaths(t *testing.T, b []byte) []string {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var paths []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				paths = append(paths, prefix+"."+k)
				walk(prefix+"."+k, e)
			}
		case []any:
			for _, e := range v {
				walk(prefix+"[]", e)
			}
		}
	}
	walk("", v)
	slices.Sort(paths)
	return slices.Compact(paths)
}

// TestDocExamples checks that every message of the design document decodes
// with no field left over, encodes back to the same fields, and survives the
// round trip unchanged.
func TestDocExamples(t *testing.T) {
	seen := map[string]bool{}
	for _, example := range docExamples(t) {
		msg, err := Decode([]byte(example))
		if err != nil {
			t.Errorf("%v\n%s", err, example)
			continue
		}
		seen[msg.Type()] = true

		// Every field of the example exists in the Go type.
		var env envelope
		json.Unmarshal([]byte(example), &env)
		dec := json.NewDecoder(bytes.NewReader(env.Data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(reflect.New(reflect.TypeOf(msg)).Interface()); err != nil {
			t.Errorf("%s: %v", msg.Type(), err)
		}

		// The Go type has no field the example lacks.
		encoded, err := Encode(msg)
		if err != nil {
			t.Fatal(err)
		}
		if want, got := keyPaths(t, []byte(example)), keyPaths(t, encoded); !slices.Equal(want, got) {
			t.Errorf("%s: fields differ from the document\ndocument: %v\nencoded:  %v", msg.Type(), want, got)
		}

		again, err := Decode(encoded)
		if err != nil || !reflect.DeepEqual(again, msg) {
			t.Errorf("%s: round trip changed the message: %+v, %v", msg.Type(), again, err)
		}
	}
	for typ := range decoders {
		if !seen[typ] {
			t.Errorf("the document has no example of %s", typ)
		}
	}
}

// TestRoundTrip covers what the document's examples leave empty, such as
// times that are null there.
func TestRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 5, 13, 0, 2, 0, time.UTC)
	later := at.Add(41 * time.Minute)
	for _, msg := range []Message{
		TicketsSync{FromRev: 1, ToRev: 2, Tickets: []Ticket{{
			Code: "KLTCSWDC", TimeMode: TimeModeUsage, Minutes: 180, IdlePauseMinutes: 5,
			ValidUntil: at.AddDate(0, 0, 90), ActivatedAt: &at, BytesElsewhere: 7, SecondsElsewhere: 60, ReplacedAt: &later,
		}}},
		SessionReport{Seq: 1, Event: EventStart, Session: Session{ID: "6f1c2e9a", TicketCode: "KLTCSWDC", StartedAt: at}},
		SessionReport{Seq: 2, Event: EventEnd, Session: Session{ID: "6f1c2e9a", TicketCode: "KLTCSWDC", StartedAt: at, EndedAt: &later, EndReason: EndIdle, Seconds: 2460}},
		ConfigAck{Rev: 3, OK: true},
	} {
		b, err := Encode(msg)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(b)
		if err != nil || !reflect.DeepEqual(got, msg) {
			t.Errorf("%s: got %+v, %v\nwant %+v", msg.Type(), got, err, msg)
		}
	}
}

func TestEncode(t *testing.T) {
	b, err := Encode(EventsAck{Upto: 5121})
	if err != nil || string(b) != `{"type":"events.ack","data":{"upto":5121}}` {
		t.Fatalf("Encode = %s, %v", b, err)
	}
	// A start event has no end reason yet.
	b, _ = Encode(SessionReport{Event: EventStart})
	if bytes.Contains(b, []byte("end_reason")) {
		t.Fatalf("start event has an end_reason: %s", b)
	}
}

func TestUnknownFieldsIgnored(t *testing.T) {
	msg, err := Decode([]byte(`{"type": "events.ack", "v": 2, "data": {"upto": 7, "new_field": {"x": [1, 2]}}}`))
	if err != nil || msg != (EventsAck{Upto: 7}) {
		t.Fatalf("Decode = %+v, %v", msg, err)
	}
}

func TestUnknownType(t *testing.T) {
	b := []byte(`{"type": "gateway.reboot", "data": {}}`)
	_, err := Decode(b)
	if !errors.Is(err, ErrUnknownType) || !strings.Contains(err.Error(), `"gateway.reboot"`) {
		t.Fatalf("Decode = %v, want ErrUnknownType naming the type", err)
	}
	if reply := ErrorReply(b, err); reply.Code != ErrorUnknownType || reply.About != "gateway.reboot" {
		t.Fatalf("ErrorReply = %+v, want code unknown_type about gateway.reboot", reply)
	}
}

func TestBadMessage(t *testing.T) {
	for _, b := range []string{
		`not json`,
		`{"type": "events.ack", "data": {"upto": "seven"}}`,
		`{"type": "events.ack"}`,
	} {
		_, err := Decode([]byte(b))
		if err == nil || errors.Is(err, ErrUnknownType) {
			t.Errorf("Decode(%s) = %v, want a bad message error", b, err)
			continue
		}
		if reply := ErrorReply([]byte(b), err); reply.Code != ErrorBadMessage {
			t.Errorf("ErrorReply for %s = %+v, want code bad_message", b, reply)
		}
	}
}
